package simrs

import (
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Pembentuk Bundle FHIR R4 (transaction) untuk SatuSehat dari SOAP final yang sudah disetujui.
//
// Cakupan saat ini: Composition (narasi SOAP) + Condition untuk diagnosis ber-kode ICD-10. Kode obat (KFA)/lab (LOINC)/
// tindakan belum dibentuk menjadi resource sendiri. Referensi Patient/Encounter/Practitioner/Organization (ID SatuSehat)
// HARUS disediakan SIMRS lewat Refs; engine tidak menebak atau membuatnya. Belum diuji terhadap server SatuSehat sungguhan.

const (
	icd10System       = "http://hl7.org/fhir/sid/icd-10"
	conditionCategory = "http://terminology.hl7.org/CodeSystem/condition-category"
	conditionClinical = "http://terminology.hl7.org/CodeSystem/condition-clinical"
)

var sectionTitle = map[string]string{"S": "Subjective", "O": "Objective", "A": "Assessment", "P": "Plan"}

// Refs adalah referensi FHIR (mis. "Patient/<id>") yang wajib disediakan SIMRS.
type Refs struct {
	Patient      string `json:"patient"`
	Encounter    string `json:"encounter"`
	Practitioner string `json:"practitioner"`
	Organization string `json:"organization"`
}

func (r Refs) missing() []string {
	var out []string
	for name, v := range map[string]string{"patient": r.Patient, "encounter": r.Encounter, "practitioner": r.Practitioner, "organization": r.Organization} {
		if v == "" {
			out = append(out, name)
		}
	}
	return out
}

var ErrRefsMissing = errors.New("fhir: referensi belum lengkap")
var ErrFixtureCode = errors.New("fhir: kode fixture tidak dapat dikirim")

func narrative(lines []string) map[string]any {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("<li>" + html.EscapeString(l) + "</li>")
	}
	if b.Len() == 0 {
		b.WriteString("<li>Tidak disebutkan</li>")
	}
	return map[string]any{"status": "generated", "div": `<div xmlns="http://www.w3.org/1999/xhtml"><ul>` + b.String() + "</ul></div>"}
}

// BuildBundle menyusun Bundle transaction. when kosong = sekarang (UTC).
func BuildBundle(soap SOAPPayload, refs Refs, when time.Time) (map[string]any, error) {
	if m := refs.missing(); len(m) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrRefsMissing, strings.Join(m, ","))
	}
	if when.IsZero() {
		when = time.Now()
	}
	ts := when.UTC().Format(time.RFC3339)
	var entries []map[string]any
	var condRefs []map[string]any
	for _, c := range soap.Codes {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(c.Code)), "FAKE-") {
			return nil, ErrFixtureCode
		}
		if c.System != "ICD10" || c.Code == "" {
			continue
		}
		url := "urn:uuid:" + uuid.NewString()
		condRefs = append(condRefs, map[string]any{"reference": url})
		entries = append(entries, map[string]any{"fullUrl": url, "resource": map[string]any{
			"resourceType":   "Condition",
			"clinicalStatus": map[string]any{"coding": []map[string]any{{"system": conditionClinical, "code": "active"}}},
			"category":       []map[string]any{{"coding": []map[string]any{{"system": conditionCategory, "code": "encounter-diagnosis"}}}},
			"code":           map[string]any{"coding": []map[string]any{{"system": icd10System, "code": c.Code, "display": c.Display}}},
			"subject":        map[string]any{"reference": refs.Patient},
			"encounter":      map[string]any{"reference": refs.Encounter},
			"recordedDate":   ts,
		}, "request": map[string]any{"method": "POST", "url": "Condition"}})
	}
	var sections []map[string]any
	for _, sec := range []struct {
		key   string
		lines []string
	}{{"S", soap.S}, {"O", soap.O}, {"A", soap.A}, {"P", soap.P}} {
		s := map[string]any{"title": sectionTitle[sec.key], "text": narrative(sec.lines)}
		if sec.key == "A" && len(condRefs) > 0 {
			s["entry"] = condRefs
		}
		sections = append(sections, s)
	}
	comp := map[string]any{
		"resourceType": "Composition", "status": "final", "type": map[string]any{"text": "Catatan SOAP"},
		"subject": map[string]any{"reference": refs.Patient}, "encounter": map[string]any{"reference": refs.Encounter},
		"date": ts, "author": []map[string]any{{"reference": refs.Practitioner}},
		"custodian": map[string]any{"reference": refs.Organization},
		"title":     "Catatan SOAP (disusun dengan bantuan AI, disetujui dokter)", "section": sections,
	}
	entries = append([]map[string]any{{"fullUrl": "urn:uuid:" + uuid.NewString(), "resource": comp,
		"request": map[string]any{"method": "POST", "url": "Composition"}}}, entries...)
	return map[string]any{"resourceType": "Bundle", "type": "transaction", "entry": entries}, nil
}
