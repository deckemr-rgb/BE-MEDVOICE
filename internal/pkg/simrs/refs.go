package simrs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// RefBinding memasangkan satu kunjungan dengan identitas FHIR yang sudah diterbitkan penyedia.
type RefBinding struct {
	ClientID      uuid.UUID `json:"client_id"`
	NoRawat       string    `json:"no_rawat"`
	DoctorSimrsID string    `json:"doctor_simrs_id"`
	Refs          Refs      `json:"refs"`
}

type visitKey struct {
	client uuid.UUID
	visit  string
	doctor string
}

var referenceID = regexp.MustCompile(`^[a-zA-Z0-9.-]{1,64}$`)

func relativeReference(reference, resource string) bool {
	value, found := strings.CutPrefix(reference, resource+"/")
	return found && referenceID.MatchString(value)
}

// NewFileRefsResolver memuat snapshot pemetaan yang disiapkan fasilitas dari berkas lokal.
func NewFileRefsResolver(path string) (RefsResolver, error) {
	const maxBytes = 4 << 20
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("refs_file_unavailable")
	}
	defer file.Close()
	limited := &io.LimitedReader{R: file, N: maxBytes + 1}
	reader := json.NewDecoder(limited)
	reader.DisallowUnknownFields()
	var rows []RefBinding
	if reader.Decode(&rows) != nil || len(rows) == 0 || reader.Decode(new(any)) != io.EOF || limited.N == 0 {
		return nil, errors.New("refs_file_invalid")
	}
	return NewRefsResolver(rows)
}

// NewRefsResolver membuat pencarian baca-saja, dibatasi tenant dan dokter, dari referensi yang sudah dipetakan.
func NewRefsResolver(bindings []RefBinding) (RefsResolver, error) {
	index := make(map[visitKey]Refs, len(bindings))
	for _, binding := range bindings {
		key := visitKey{binding.ClientID, strings.TrimSpace(binding.NoRawat), strings.TrimSpace(binding.DoctorSimrsID)}
		refs := binding.Refs
		if key.client == uuid.Nil || key.visit == "" || key.doctor == "" ||
			!relativeReference(refs.Patient, "Patient") || !relativeReference(refs.Encounter, "Encounter") ||
			!relativeReference(refs.Practitioner, "Practitioner") || !relativeReference(refs.Organization, "Organization") {
			return nil, errors.New("refs_invalid_binding")
		}
		if _, duplicate := index[key]; duplicate {
			return nil, errors.New("refs_duplicate_binding")
		}
		index[key] = refs
	}
	return func(ctx context.Context, noRawat, doctorSimrsID string) (*Refs, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clientID, ok := ClientFrom(ctx)
		if !ok || clientID == uuid.Nil {
			return nil, nil
		}
		refs, exists := index[visitKey{clientID, strings.TrimSpace(noRawat), strings.TrimSpace(doctorSimrsID)}]
		if !exists {
			return nil, nil
		}
		return &refs, nil
	}, nil
}
