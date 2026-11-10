// Package vocab memuat kosakata medis (vocab.txt) dan nama obat (drugs.txt) dari folder konfigurasi.
// Dipakai sebagai initial_prompt Whisper dan daftar sebutan yang diperiksa validator.
package vocab

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Vocab struct {
	Terms []string
	Drugs []string
}

// Load membaca kedua berkas; berkas yang tidak ada dianggap kosong (bukan galat) agar server tetap bisa naik.
func Load(dir string) (*Vocab, error) {
	terms, err := readLines(filepath.Join(dir, "vocab.txt"))
	if err != nil {
		return nil, err
	}
	drugs, err := readLines(filepath.Join(dir, "drugs.txt"))
	if err != nil {
		return nil, err
	}
	return &Vocab{Terms: terms, Drugs: drugs}, nil
}

// InitialPrompt: kalimat pengantar + daftar istilah untuk membantu STT mengenali kosakata medis.
func (v *Vocab) InitialPrompt() string {
	all := append(append([]string{}, v.Terms...), v.Drugs...)
	return "Percakapan dokter dan pasien. Istilah: " + strings.Join(all, ", ") + "."
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vocab: buka %s: %w", path, err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		out = append(out, ln)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("vocab: baca %s: %w", path, err)
	}
	return out, nil
}
