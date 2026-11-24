// Package embed turns text into vectors for search by meaning (SPEC.md
// §8.2). The model is all-MiniLM-L6-v2 (a 6-layer BERT sentence encoder,
// Apache-2.0, model/LICENSE.txt), run in plain Go. It is used from its own
// files in the data folder, which are rewritten from a spare copy built into
// the program when missing or damaged (files.go), so nothing is downloaded.
// The weights (large matrices as 8-bit rows) are expanded into memory on
// first use and released after IdleUnload without use.
package embed

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// ModelName identifies the vectors this package makes; stored vectors made
// by another model are never compared with these.
const ModelName = "all-MiniLM-L6-v2-q8"

// Dim is the length of every vector.
const Dim = 384

// MaxTokens caps the word pieces read per text, [CLS] and [SEP] included
// (the model's own sequence limit).
const MaxTokens = 256

// IdleUnload: the expanded weights (~90 MB) are released after this long
// without use, and rebuilt on the next call (~0.2 s).
const IdleUnload = 5 * time.Minute

// Workers is how many CPU cores one embedding uses at most.
var Workers = max(1, runtime.NumCPU()/2)

// RetryAfter: after the model failed to load, it is not tried again for
// this long (unless Retry is called), so a lasting problem doesn't cost CPU
// or fill the log on every search and indexing round.
const RetryAfter = time.Minute

var (
	//go:embed model/vocab.txt
	vocabFile string
	//go:embed model/model.bin
	modelFile []byte
	//go:embed model/model.sha256
	modelSum string
)

const (
	clsToken = "[CLS]"
	sepToken = "[SEP]"
)

type layer struct {
	q, k, v, attnOut, inter, out linear
	attnNorm, outNorm            layerNorm
}

type linear struct {
	w       []float32 // out × in, row-major
	b       []float32
	in, out int
}

type layerNorm struct{ g, b []float32 }

type model struct {
	vocab         map[string]int32
	unk, cls, sep int32
	word, pos     []float32 // rows × Dim
	typ           []float32 // token type 0
	embNorm       layerNorm
	layers        []layer
	heads         int
	eps           float32
}

// state's lock is only held briefly, so status reads never wait on disk
// work; loadMu serializes the slow work (reading, checking, repairing and
// expanding the model files) so two loads or repairs never overlap.
var loadMu sync.Mutex

var state struct {
	sync.Mutex
	m          *model
	lastUse    time.Time
	timer      *time.Timer
	loadErr    error // the last failed load, until a load succeeds
	errAt      time.Time
	repairedAt time.Time // when the data-folder copy was last rewritten from the spare
}

// Status describes whether the model is usable right now.
type Status struct {
	Loaded   bool      // the weights are in memory
	Err      error     // the last load failed with this (nil: fine or not tried yet)
	ErrAt    time.Time // when
	RetryAt  time.Time // when it will be tried again by itself
	Repaired time.Time // when its files were last rewritten from the spare (zero: never)
}

// CurrentStatus reports the model's state without loading it.
func CurrentStatus() Status {
	state.Lock()
	defer state.Unlock()
	st := Status{Loaded: state.m != nil, Err: state.loadErr, ErrAt: state.errAt, Repaired: state.repairedAt}
	if state.loadErr != nil {
		st.RetryAt = state.errAt.Add(RetryAfter)
	}
	return st
}

// Retry loads the model now, even if a recent load failed, and returns the
// result.
func Retry() error {
	state.Lock()
	state.loadErr = nil
	state.Unlock()
	_, err := acquire()
	return err
}

// Vector embeds text. It returns a nil vector (and no error) for a text
// with no word pieces. It stops early with ctx's error when ctx ends.
func Vector(ctx context.Context, text string) ([]float32, error) {
	m, err := acquire()
	if err != nil {
		return nil, err
	}
	ids := m.tokens(text)
	if len(ids) <= 2 {
		return nil, nil // only [CLS] and [SEP]
	}
	return m.forward(ctx, ids)
}

// Cosine of two normalized vectors.
func Cosine(a, b []float32) float32 {
	if len(a) != len(b) {
		return 0
	}
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

func acquire() (*model, error) {
	if m, err, done := inUse(); done {
		return m, err
	}
	loadMu.Lock()
	defer loadMu.Unlock()
	if m, err, done := inUse(); done { // loaded (or failed) while we waited
		return m, err
	}
	m, err := safeLoad(Dir())
	state.Lock()
	defer state.Unlock()
	if err != nil {
		state.loadErr, state.errAt = err, time.Now()
		return nil, err
	}
	state.m, state.loadErr = m, nil
	state.lastUse = time.Now()
	if state.timer == nil {
		state.timer = time.AfterFunc(IdleUnload, releaseIfIdle)
	}
	return m, nil
}

// inUse returns the loaded model (marking it used), or the recent load
// error; done is false when a load should be attempted.
func inUse() (m *model, err error, done bool) {
	state.Lock()
	defer state.Unlock()
	if state.m != nil {
		state.lastUse = time.Now()
		if state.timer == nil {
			state.timer = time.AfterFunc(IdleUnload, releaseIfIdle)
		}
		return state.m, nil, true
	}
	if state.loadErr != nil && time.Since(state.errAt) < RetryAfter {
		return nil, state.loadErr, true
	}
	return nil, nil, false
}

func releaseIfIdle() {
	state.Lock()
	if idle := time.Since(state.lastUse); idle < IdleUnload {
		state.timer = time.AfterFunc(IdleUnload-idle, releaseIfIdle)
		state.Unlock()
		return
	}
	state.m, state.timer = nil, nil
	state.Unlock()
	debug.FreeOSMemory() // give the ~90 MB back to the system now
}

// tokens returns [CLS] + word pieces + [SEP], cut to MaxTokens.
func (m *model) tokens(text string) []int32 {
	ids := []int32{m.cls}
	for _, w := range preTokenize(normalize(text)) {
		for _, id := range wordPiece(w, m.vocab, m.unk) {
			if len(ids) == MaxTokens-1 {
				return append(ids, m.sep)
			}
			ids = append(ids, id)
		}
	}
	return append(ids, m.sep)
}

// forward runs the encoder and returns the normalized mean of its outputs.
func (m *model) forward(ctx context.Context, ids []int32) ([]float32, error) {
	t := len(ids)
	x := make([]float32, t*Dim)
	for i, id := range ids {
		row := x[i*Dim : (i+1)*Dim]
		w, p := m.word[int(id)*Dim:], m.pos[i*Dim:]
		for j := range row {
			row[j] = w[j] + p[j] + m.typ[j]
		}
	}
	m.embNorm.apply(x, t, m.eps)

	headDim := Dim / m.heads
	scale := float32(1 / math.Sqrt(float64(headDim)))
	q, k, v := make([]float32, t*Dim), make([]float32, t*Dim), make([]float32, t*Dim)
	attn := make([]float32, t*Dim) // attention output
	tmp := make([]float32, t*Dim)
	scores := make([]float32, t)
	var inter []float32 // one buffer for every layer's feed-forward step
	for _, l := range m.layers {
		if err := ctx.Err(); err != nil {
			return nil, err // the search was abandoned
		}
		l.q.apply(x, q, t)
		l.k.apply(x, k, t)
		l.v.apply(x, v, t)
		for h := 0; h < m.heads; h++ {
			off := h * headDim
			for i := 0; i < t; i++ {
				qi := q[i*Dim+off : i*Dim+off+headDim]
				maxS := float32(math.Inf(-1))
				for j := 0; j < t; j++ {
					s := dot(qi, k[j*Dim+off:j*Dim+off+headDim]) * scale
					scores[j] = s
					maxS = max(maxS, s)
				}
				var sum float32
				for j := range scores[:t] {
					scores[j] = float32(math.Exp(float64(scores[j] - maxS)))
					sum += scores[j]
				}
				out := attn[i*Dim+off : i*Dim+off+headDim]
				clear(out)
				for j := 0; j < t; j++ {
					p := scores[j] / sum
					vj := v[j*Dim+off : j*Dim+off+headDim]
					for d := range out {
						out[d] += p * vj[d]
					}
				}
			}
		}
		l.attnOut.apply(attn, tmp, t)
		for i := range x {
			x[i] += tmp[i]
		}
		l.attnNorm.apply(x, t, m.eps)

		if need := t * l.inter.out; cap(inter) < need {
			inter = make([]float32, need)
		} else {
			inter = inter[:need]
		}
		l.inter.apply(x, inter, t)
		for i, h := range inter {
			inter[i] = float32(0.5 * float64(h) * (1 + math.Erf(float64(h)/math.Sqrt2)))
		}
		l.out.apply(inter, tmp, t)
		for i := range x {
			x[i] += tmp[i]
		}
		l.outNorm.apply(x, t, m.eps)
	}

	mean := make([]float32, Dim)
	for i := 0; i < t; i++ {
		for j, val := range x[i*Dim : (i+1)*Dim] {
			mean[j] += val
		}
	}
	var norm float64
	for j := range mean {
		mean[j] /= float32(t)
		norm += float64(mean[j]) * float64(mean[j])
	}
	if norm == 0 {
		return nil, nil
	}
	inv := float32(1 / math.Sqrt(norm))
	for j := range mean {
		mean[j] *= inv
	}
	return mean, nil
}

// apply computes dst[t×out] = src[t×in] · wᵀ + b, rows split over Workers.
func (l linear) apply(src, dst []float32, t int) {
	var wg sync.WaitGroup
	per := (l.out + Workers - 1) / Workers
	for start := 0; start < l.out; start += per {
		end := min(start+per, l.out)
		wg.Add(1)
		go func(start, end int) {
			defer wg.Done()
			for o := start; o < end; o++ {
				w := l.w[o*l.in : (o+1)*l.in]
				b := l.b[o]
				for i := 0; i < t; i++ {
					dst[i*l.out+o] = dot(src[i*l.in:(i+1)*l.in], w) + b
				}
			}
		}(start, end)
	}
	wg.Wait()
}

func (n layerNorm) apply(x []float32, t int, eps float32) {
	d := len(n.g)
	for i := 0; i < t; i++ {
		row := x[i*d : (i+1)*d]
		var mean, vari float32
		for _, v := range row {
			mean += v
		}
		mean /= float32(d)
		for _, v := range row {
			vari += (v - mean) * (v - mean)
		}
		vari /= float32(d)
		inv := float32(1 / math.Sqrt(float64(vari+eps)))
		for j, v := range row {
			row[j] = (v-mean)*inv*n.g[j] + n.b[j]
		}
	}
}

// dot of two equal-length slices, four lanes at a time.
func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

// safeLoad loads the model files (repairing them if needed), with a
// malformed file turned into an error rather than a crash of the helper.
// The caller holds loadMu.
func safeLoad(dir string) (m *model, err error) {
	defer func() {
		if r := recover(); r != nil {
			m, err = nil, fmt.Errorf("embed: the search model files are malformed (%v); run: leftoff meaning repair", r)
		}
	}()
	modelData, vocab, _, err := modelFiles(dir, false)
	if err != nil {
		return nil, err
	}
	return load(modelData, vocab)
}

// load expands the model files (see gen/main.go for their layout).
func load(modelFile []byte, vocabFile string) (*model, error) {
	nl := bytes.IndexByte(modelFile, '\n')
	if nl < 0 {
		return nil, fmt.Errorf("embed: model file has no header")
	}
	var head struct {
		Tensors []struct {
			Name   string `json:"name"`
			Shape  []int  `json:"shape"`
			Kind   string `json:"kind"`
			Offset int    `json:"offset"`
		} `json:"tensors"`
		Config struct {
			Hidden int     `json:"hidden_size"`
			Heads  int     `json:"num_attention_heads"`
			Layers int     `json:"num_hidden_layers"`
			Eps    float32 `json:"layer_norm_eps"`
		} `json:"config"`
	}
	if err := json.Unmarshal(modelFile[:nl], &head); err != nil {
		return nil, fmt.Errorf("embed: model header: %w", err)
	}
	if head.Config.Hidden != Dim || head.Config.Heads == 0 || Dim%head.Config.Heads != 0 {
		return nil, fmt.Errorf("embed: unexpected model config %+v", head.Config)
	}
	data := modelFile[nl+1:]
	tensors := map[string][]float32{}
	shapes := map[string][]int{}
	for _, t := range head.Tensors {
		size := 1
		for _, s := range t.Shape {
			size *= s
		}
		vals := make([]float32, size)
		switch t.Kind {
		case "f32":
			if t.Offset+size*4 > len(data) {
				return nil, fmt.Errorf("embed: %s out of range", t.Name)
			}
			for i := range vals {
				vals[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[t.Offset+i*4:]))
			}
		case "q8":
			rows, cols := t.Shape[0], t.Shape[1]
			if t.Offset+rows*(4+cols) > len(data) {
				return nil, fmt.Errorf("embed: %s out of range", t.Name)
			}
			for r := 0; r < rows; r++ {
				at := t.Offset + r*(4+cols)
				scale := math.Float32frombits(binary.LittleEndian.Uint32(data[at:]))
				for c, q := range data[at+4 : at+4+cols] {
					vals[r*cols+c] = float32(int8(q)) * scale
				}
			}
		default:
			return nil, fmt.Errorf("embed: %s has unknown kind %q", t.Name, t.Kind)
		}
		tensors[t.Name] = vals
		shapes[t.Name] = t.Shape
	}
	var missing []string
	get := func(name string) []float32 {
		v, ok := tensors[name]
		if !ok {
			missing = append(missing, name)
		}
		return v
	}
	lin := func(p string) linear {
		s := shapes[p+".weight"]
		l := linear{w: get(p + ".weight"), b: get(p + ".bias")}
		if len(s) == 2 {
			l.out, l.in = s[0], s[1]
		}
		return l
	}
	norm := func(p string) layerNorm { return layerNorm{g: get(p + ".weight"), b: get(p + ".bias")} }

	m := &model{heads: head.Config.Heads, eps: head.Config.Eps}
	m.word = get("embeddings.word_embeddings.weight")
	m.pos = get("embeddings.position_embeddings.weight")
	m.typ = get("embeddings.token_type_embeddings.weight")
	m.embNorm = norm("embeddings.LayerNorm")
	for i := 0; i < head.Config.Layers; i++ {
		p := fmt.Sprintf("encoder.layer.%d.", i)
		m.layers = append(m.layers, layer{
			q: lin(p + "attention.self.query"), k: lin(p + "attention.self.key"), v: lin(p + "attention.self.value"),
			attnOut: lin(p + "attention.output.dense"), attnNorm: norm(p + "attention.output.LayerNorm"),
			inter: lin(p + "intermediate.dense"), out: lin(p + "output.dense"), outNorm: norm(p + "output.LayerNorm"),
		})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("embed: model file lacks %s", strings.Join(missing, ", "))
	}
	if len(m.pos) < MaxTokens*Dim || len(m.typ) < Dim {
		return nil, fmt.Errorf("embed: position or type table too small")
	}

	lines := strings.Split(strings.TrimSuffix(vocabFile, "\n"), "\n")
	if len(lines)*Dim != len(m.word) {
		return nil, fmt.Errorf("embed: %d word pieces but %d embedding rows", len(lines), len(m.word)/Dim)
	}
	m.vocab = make(map[string]int32, len(lines))
	for i, t := range lines {
		m.vocab[t] = int32(i)
	}
	var ok1, ok2, ok3 bool
	m.unk, ok1 = m.vocab[unkToken]
	m.cls, ok2 = m.vocab[clsToken]
	m.sep, ok3 = m.vocab[sepToken]
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("embed: vocabulary lacks a special token")
	}
	return m, nil
}
