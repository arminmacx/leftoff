package embed

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The model is used from its own files in leftoff's data folder
// (models/<ModelName>/model.bin and vocab.txt), so a problem with them never
// means reinstalling leftoff: when they are missing or damaged, they are
// rewritten from the spare copy built into the program. Only when both
// copies are damaged does leftoff itself need reinstalling.

const (
	modelFileName = "model.bin"
	vocabFileName = "vocab.txt"
)

var modelDir string // "" until SetDataDir: then the built-in copy is used directly

// SetDataDir makes the model load from (and be repaired into) its folder in
// leftoff's data folder.
func SetDataDir(dataDir string) {
	state.Lock()
	defer state.Unlock()
	modelDir = filepath.Join(dataDir, "models", ModelName)
}

// Dir is the model's folder in the data folder ("" before SetDataDir).
func Dir() string {
	state.Lock()
	defer state.Unlock()
	return modelDir
}

// FileCheck says what checking the model files found.
type FileCheck struct {
	Repaired bool // the data-folder copy was missing or damaged and was rewritten from the spare
	SpareOK  bool // the spare copy inside the program is intact
}

// Check verifies the model files (~0.1 s, nothing kept in memory),
// repairing the data-folder copy from the spare when needed. A failure is
// recorded like a failed load, so the status shows it before anyone
// searches; a successful check clears an earlier failure.
func Check() (FileCheck, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	_, _, fc, err := modelFiles(Dir(), false)
	state.Lock()
	defer state.Unlock()
	switch {
	case err != nil && state.m == nil: // a loaded model keeps working; only the next load would fail
		state.loadErr, state.errAt = err, time.Now()
	case err == nil && state.m == nil:
		state.loadErr = nil // fixed (e.g. repaired): the next use loads it
	}
	return fc, err
}

// Repair rewrites the data-folder copy from the spare, whatever its state.
func Repair() (FileCheck, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	_, _, fc, err := modelFiles(Dir(), true)
	if err == nil {
		state.Lock()
		state.loadErr = nil
		state.Unlock()
	}
	return fc, err
}

func expectedSum() string { return strings.TrimSpace(modelSum) }

func sumOf(model []byte, vocab string) string {
	h := sha256.New()
	h.Write(model)
	h.Write([]byte(vocab))
	return hex.EncodeToString(h.Sum(nil))
}

// modelFiles returns the model files to load: the copy in dir if it is
// intact, else the spare after writing it into dir. The caller holds
// loadMu.
func modelFiles(dir string, forceRepair bool) (model []byte, vocab string, fc FileCheck, err error) {
	fc.SpareOK = spareOK()
	if dir == "" {
		if !fc.SpareOK {
			return nil, "", fc, errors.New("embed: the search model inside leftoff is damaged; reinstall leftoff")
		}
		return modelFile, vocabFile, fc, nil
	}
	if !forceRepair {
		m, errM := os.ReadFile(filepath.Join(dir, modelFileName))
		v, errV := os.ReadFile(filepath.Join(dir, vocabFileName))
		if errM == nil && errV == nil && sumOf(m, string(v)) == expectedSum() {
			return m, string(v), fc, nil
		}
	}
	if !fc.SpareOK {
		return nil, "", fc, fmt.Errorf("embed: the search model in %s is missing or damaged, and so is the spare copy inside leftoff; reinstall leftoff", dir)
	}
	if err := writeModelFiles(dir); err != nil {
		return nil, "", fc, fmt.Errorf("embed: the search model in %s is missing or damaged and couldn't be rewritten: %w", dir, err)
	}
	fc.Repaired = true
	state.Lock()
	state.repairedAt = time.Now()
	state.Unlock()
	return modelFile, vocabFile, fc, nil
}

// spareOK reports whether the spare copy inside the program is intact. It
// can't change while leftoff runs, so it is hashed only once; reading it
// brought its pages into memory, which go again (dropPages).
var spareOK = sync.OnceValue(func() bool {
	ok := sumOf(modelFile, vocabFile) == expectedSum()
	dropPages(modelFile)
	return ok
})

// writeModelFiles writes the spare copy into dir, each file atomically
// through its own temporary file, so another leftoff process repairing at
// the same moment (the helper and a terminal command) can't spoil it.
func writeModelFiles(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{modelFileName: modelFile, vocabFileName: []byte(vocabFile)} {
		f, err := os.CreateTemp(dir, name+".*.tmp")
		if err != nil {
			return err
		}
		tmp := f.Name()
		_, werr := f.Write(data)
		serr := f.Sync()
		cerr := f.Close()
		if err := errors.Join(werr, serr, cerr); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}
