//go:build ignore

// Command gen packs a BERT sentence-embedding model (Hugging Face
// model.safetensors with F32 tensors, and its WordPiece tokenizer.json) into
// leftoff's built-in model files:
//
//   - vocab.txt: one word piece per line; line number = token ID.
//   - model.sha256: the SHA-256 of model.bin and vocab.txt (in that
//     order), in hex, so leftoff can tell a damaged copy from a good one.
//   - model.bin: a JSON header line {"tensors":[{name, shape, kind, offset}],
//     "config":{…}}, then the tensor data. kind "q8": per row a float32
//     scale then int8 values (row = scale × values); kind "f32": float32
//     values. All little-endian.
//
// Matrices with more than q8MinElems elements are stored as q8.
// Run: go run gen/main.go <model-dir> <out-dir>
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const q8MinElems = 100_000

type tensorInfo struct {
	Name   string `json:"name"`
	Shape  []int  `json:"shape"`
	Kind   string `json:"kind"`
	Offset int    `json:"offset"`
}

func main() {
	if len(os.Args) != 3 {
		fail(fmt.Errorf("usage: go run gen/main.go <model-dir> <out-dir>"))
	}
	in, out := os.Args[1], os.Args[2]

	var tok struct {
		Model struct {
			Type  string         `json:"type"`
			Vocab map[string]int `json:"vocab"`
		} `json:"model"`
	}
	data, err := os.ReadFile(filepath.Join(in, "tokenizer.json"))
	check(err)
	check(json.Unmarshal(data, &tok))
	if tok.Model.Type != "WordPiece" {
		fail(fmt.Errorf("tokenizer is %s, want WordPiece", tok.Model.Type))
	}
	vocab := make([]string, len(tok.Model.Vocab))
	for t, id := range tok.Model.Vocab {
		if id < 0 || id >= len(vocab) || vocab[id] != "" || t == "" || strings.ContainsAny(t, "\n\r") {
			fail(fmt.Errorf("unusable vocab entry %q = %d", t, id))
		}
		vocab[id] = t
	}

	var cfg map[string]any
	data, err = os.ReadFile(filepath.Join(in, "config.json"))
	check(err)
	check(json.Unmarshal(data, &cfg))

	st, err := os.ReadFile(filepath.Join(in, "model.safetensors"))
	check(err)
	n := binary.LittleEndian.Uint64(st[:8])
	var header map[string]json.RawMessage
	check(json.Unmarshal(st[8:8+n], &header))
	var names []string
	for name := range header {
		if name == "__metadata__" || name == "embeddings.position_ids" || strings.HasPrefix(name, "pooler.") {
			continue // metadata, a fixed 0..511 index, and a head sentence embeddings don't use
		}
		names = append(names, name)
	}
	sort.Strings(names)

	var body []byte
	var infos []tensorInfo
	var worst float64
	for _, name := range names {
		var t struct {
			Dtype   string  `json:"dtype"`
			Shape   []int   `json:"shape"`
			Offsets []int64 `json:"data_offsets"`
		}
		check(json.Unmarshal(header[name], &t))
		if t.Dtype != "F32" {
			fail(fmt.Errorf("%s is %s, want F32", name, t.Dtype))
		}
		raw := st[8+int64(n)+t.Offsets[0] : 8+int64(n)+t.Offsets[1]]
		vals := make([]float32, len(raw)/4)
		for i := range vals {
			vals[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		}
		info := tensorInfo{Name: name, Shape: t.Shape, Kind: "f32", Offset: len(body)}
		if len(t.Shape) == 2 && len(vals) > q8MinElems {
			info.Kind = "q8"
			cols := t.Shape[1]
			for r := 0; r < t.Shape[0]; r++ {
				row := vals[r*cols : (r+1)*cols]
				var maxAbs float32
				for _, v := range row {
					maxAbs = max(maxAbs, float32(math.Abs(float64(v))))
				}
				scale := maxAbs / 127
				body = binary.LittleEndian.AppendUint32(body, math.Float32bits(scale))
				var dot, na, nb float64
				for _, v := range row {
					q := int8(0)
					if scale > 0 {
						q = int8(math.Round(float64(v / scale)))
					}
					body = append(body, byte(q))
					back := float64(q) * float64(scale)
					dot += float64(v) * back
					na += float64(v) * float64(v)
					nb += back * back
				}
				if na > 0 && nb > 0 {
					worst = max(worst, 1-dot/math.Sqrt(na*nb))
				}
			}
		} else {
			for _, v := range vals {
				body = binary.LittleEndian.AppendUint32(body, math.Float32bits(v))
			}
		}
		infos = append(infos, info)
	}
	head, err := json.Marshal(map[string]any{"tensors": infos, "config": cfg})
	check(err)
	check(os.MkdirAll(out, 0o755))
	vocabData := []byte(strings.Join(vocab, "\n") + "\n")
	modelData := append(append(head, '\n'), body...)
	sum := sha256.New()
	sum.Write(modelData)
	sum.Write(vocabData)
	check(os.WriteFile(filepath.Join(out, "vocab.txt"), vocabData, 0o644))
	check(os.WriteFile(filepath.Join(out, "model.bin"), modelData, 0o644))
	check(os.WriteFile(filepath.Join(out, "model.sha256"), []byte(hex.EncodeToString(sum.Sum(nil))+"\n"), 0o644))
	fmt.Printf("%d tensors, %d bytes; largest per-row cosine loss from 8-bit storage: %.6f\n", len(infos), len(body), worst)
}

func check(err error) {
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
