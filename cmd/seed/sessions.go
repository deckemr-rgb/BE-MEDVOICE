package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"medvoice-server/internal/features/consult"
	"medvoice-server/internal/pkg/auditlog"
)

// Sesi konsultasi contoh (fiktif) supaya layar review, riwayat, dan pengiriman bisa dicoba tanpa menjalankan ai-backend.
// Datanya ditulis lewat repository consult yang sama dengan pipeline sungguhan (transkrip -> analisis -> SOAP ->
// persetujuan -> kirim), jadi bentuknya persis seperti hasil rekaman asli. Isi percakapannya rekaan.

// sampleCase: satu konsultasi, sejajar dengan samplePatients (indeks yang sama).
type sampleCase struct {
	keluhan, riwayat, vital, fisik      string // ucapan pasien / dokter (kalimat utuh, dipakai sebagai kutipan)
	dx, icd, icdDisplay, icdAlt, altDsp string
	obat, dosis, edukasi, rencana       string
}

var sampleCases = []sampleCase{
	{"Saya mau kontrol tekanan darah, Dok, obatnya sudah habis tiga hari.", "Saya punya darah tinggi sejak lima tahun lalu dan tidak ada alergi obat.",
		"Tekanan darah 150 per 95, nadi 82 kali per menit.", "Jantung dan paru dalam batas normal.",
		"hipertensi esensial", "I10", "Essential (primary) hypertension", "I11.9", "Hypertensive heart disease without heart failure",
		"amlodipin", "10 mg satu kali sehari", "Kurangi garam dan olahraga ringan tiga puluh menit setiap hari.", "Kontrol kembali satu bulan lagi."},
	{"Kepala saya sakit sudah lima hari, Dok, terasa seperti diikat.", "Akhir-akhir ini saya kurang tidur karena lembur, tidak ada mual atau muntah.",
		"Tekanan darah 120 per 80, suhu 36,7 derajat.", "Pemeriksaan saraf tidak ada kelainan.",
		"nyeri kepala tipe tegang", "G44.2", "Tension-type headache", "R51", "Headache",
		"parasetamol", "500 mg tiga kali sehari bila nyeri", "Tidur cukup dan kurangi menatap layar terlalu lama.", "Kembali bila nyeri memberat atau disertai muntah."},
	{"Saya demam dan batuk sudah tiga hari, Dok.", "Batuknya berdahak putih, tidak sesak, dan belum minum obat apa pun.",
		"Suhu 38,2 derajat, nadi 96 kali per menit.", "Tenggorokan kemerahan, suara napas paru bersih.",
		"infeksi saluran pernapasan atas akut", "J06.9", "Acute upper respiratory infection, unspecified", "J00", "Acute nasopharyngitis [common cold]",
		"parasetamol", "500 mg tiga kali sehari bila demam", "Banyak minum air putih dan istirahat yang cukup.", "Kembali bila demam lebih dari tiga hari atau timbul sesak."},
	{"Ulu hati saya nyeri dan perih, Dok, terutama kalau telat makan.", "Saya sering minum kopi dan makan pedas, belum pernah muntah darah.",
		"Tekanan darah 110 per 70, nadi 80 kali per menit.", "Ada nyeri tekan di daerah ulu hati.",
		"dispepsia", "K30", "Functional dyspepsia", "K29.7", "Gastritis, unspecified",
		"omeprazol", "20 mg satu kali sehari sebelum makan", "Makan teratur, hindari kopi dan makanan pedas.", "Kontrol dua minggu lagi bila keluhan belum membaik."},
	{"Saya kontrol gula darah, Dok, belakangan sering haus dan sering kencing.", "Saya kencing manis sejak delapan tahun lalu dan rutin minum obat.",
		"Tekanan darah 130 per 85, gula darah sewaktu 240.", "Kedua kaki tidak ada luka, perabaan masih baik.",
		"diabetes melitus tipe 2", "E11.9", "Type 2 diabetes mellitus without complications", "E11.6", "Type 2 diabetes mellitus with other specified complications",
		"metformin", "500 mg dua kali sehari sesudah makan", "Atur pola makan, kurangi gula dan nasi berlebih.", "Periksa HbA1c dan kontrol kembali satu bulan lagi."},
	{"Kulit anak saya muncul ruam merah dan gatal, Dok.", "Ruamnya muncul sejak ganti sabun mandi, tidak ada demam.",
		"Suhu 36,8 derajat.", "Tampak ruam kemerahan di kedua lengan.",
		"dermatitis kontak", "L25.9", "Unspecified contact dermatitis, unspecified cause", "L30.9", "Dermatitis, unspecified",
		"salep hidrokortison", "dioles tipis dua kali sehari", "Hentikan sabun yang baru dan jangan digaruk.", "Kontrol satu minggu lagi."},
	{"Pinggang saya nyeri sejak mengangkat barang berat, Dok.", "Nyerinya tidak menjalar ke kaki dan tidak ada kesemutan.",
		"Tekanan darah 125 per 80, nadi 78 kali per menit.", "Ada nyeri tekan otot pinggang, gerak kaki normal.",
		"nyeri punggung bawah", "M54.5", "Low back pain", "M54.9", "Dorsalgia, unspecified",
		"ibuprofen", "400 mg tiga kali sehari sesudah makan", "Hindari mengangkat beban berat dan lakukan peregangan ringan.", "Kembali bila nyeri menjalar ke kaki."},
}

// Tahap sesi contoh per dokter, urut menurut pasien pertamanya: sudah terkirim, menunggu review, sudah disetujui.
var sessionStages = []string{consult.StatusSubmitted, consult.StatusReview, consult.StatusApproved}

const demoICDVisit = "SIMULASI-ICD-DENGUE-2010"

type sampleCode struct {
	system, code, display, finding string
}

func seedDengueCodes(ctx context.Context, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, repo consult.Repository, clientID uuid.UUID) error {
	var userID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM account.users WHERE client_id = $1 AND email = 'budi@rs-saya.example'`,
		clientID).Scan(&userID); err != nil {
		return err
	}
	sessions, err := repo.LastSessionsByNoRawat(ctx, userID)
	if err != nil {
		return err
	}
	if _, exists := sessions[demoICDVisit]; exists {
		return nil
	}
	c := sampleCase{
		keluhan: "Saya demam empat hari dan hari ini terasa sangat lemas.",
		riwayat: "Ini percakapan fiktif untuk menguji tampilan kode.",
		vital:   "Saturasi oksigen 94 persen.", fisik: "Pada simulasi, pemeriksaan juga mencatat cairan pleura dan asites.",
		dx: "dengue shock syndrome", icd: "A91", icdDisplay: "Demam berdarah dengue",
		obat: "cairan infus", dosis: "sesuai catatan simulasi",
		edukasi: "Hasil ini bagian dari latihan MedVoice.", rencana: "Evaluasi ulang sesuai catatan simulasi.",
	}
	extras := []sampleCode{
		{"ICD10", "D69.6", "Trombositopenia tidak spesifik", "Trombositopenia tidak spesifik"},
		{"ICD10", "E86", "Deplesi volume", "Deplesi volume"},
		{"ICD10", "J90", "Efusi pleura yang tidak diklasifikasikan di tempat lain", "Efusi pleura"},
		{"ICD10", "R18", "Asites", "Asites"},
		{"ICD9CM", "38.93", "Kateterisasi vena yang tidak diklasifikasikan di tempat lain", "Pemasangan kateter vena perifer"},
		{"ICD9CM", "89.65", "Pengukuran gas darah arteri sistemik", "Pengukuran gas darah arteri"},
		{"ICD9CM", "93.96", "Pemberian oksigen lain", "Pemberian oksigen melalui kanula nasal"},
		{"ICD9CM", "99.05", "Transfusi trombosit", "Transfusi trombosit"},
		{"ICD9CM", "99.18", "Injeksi atau infus elektrolit", "Infus elektrolit"},
	}
	return seedSession(ctx, repo, clientID, userID, "dr. Budi Santoso", demoICDVisit, c, consult.StatusSubmitted, extras...)
}

func capFirst(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// seedSessions membuat sesi contoh untuk beberapa pasien pertama tiap dokter. Aman diulang: no_rawat yang sudah punya
// sesi dilewati.
func seedSessions(ctx context.Context, pool interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, repo consult.Repository, clientID uuid.UUID, h hospital, today time.Time) error {
	made := 0
	for j, d := range h.doctor {
		var uid uuid.UUID
		if err := pool.QueryRow(ctx, `SELECT id FROM account.users WHERE lower(email) = lower($1)`, d.Email).Scan(&uid); err != nil {
			return fmt.Errorf("dokter %s: %w", d.Email, err)
		}
		have, err := repo.LastSessionsByNoRawat(ctx, uid)
		if err != nil {
			return err
		}
		k := 0
		for i, p := range samplePatients {
			if i%len(h.doctor) != j || p.state != "menunggu" || k >= len(sessionStages) {
				continue
			}
			stage := sessionStages[k]
			k++
			noRawat := fmt.Sprintf("%s/%04d", today.Format("2006/01/02"), i+1)
			if _, ok := have[noRawat]; ok {
				continue
			}
			if err := seedSession(ctx, repo, clientID, uid, d.DisplayName, noRawat, sampleCases[i], stage); err != nil {
				return fmt.Errorf("sesi %s (%s): %w", noRawat, d.Email, err)
			}
			made++
		}
	}
	if made > 0 {
		fmt.Println("  sesi contoh", h.name+":", made)
	}
	return nil
}

func seedSession(ctx context.Context, repo consult.Repository, clientID, userID uuid.UUID, doctor, noRawat string, c sampleCase, stage string, extraCodes ...sampleCode) error {
	actor := auditlog.Actor{Type: auditlog.ActorUser, ID: userID.String(), ClientID: clientID}
	s := consult.Session{ClientID: clientID, UserID: userID, NoRawat: noRawat}
	if err := repo.CreateSession(ctx, &s, consult.Consent{RecordedBy: doctor, Note: "data contoh"}, actor.Entry("session.create")); err != nil {
		return err
	}
	if err := repo.Finish(ctx, s, actor.Entry("session.finish")); err != nil {
		return err
	}
	// Tandai job STT berjalan segera, supaya worker server yang sedang hidup tidak ikut mengambil sesi contoh ini.
	if err := repo.SetJob(ctx, s.ID, "stt", consult.JobRunning, ""); err != nil {
		return err
	}

	diagnosis := "Ini mengarah ke " + c.dx + "."
	if len(extraCodes) > 0 {
		diagnosis = "Diagnosis simulasi: " + c.dx + "."
	}
	plan := fmt.Sprintf("%s Saya resepkan %s %s. %s %s", diagnosis, c.obat, c.dosis, c.edukasi, c.rencana)
	exam := "Saya periksa dulu ya. " + c.vital + " " + c.fisik
	texts := []struct{ speaker, text string }{
		{consult.SpeakerDoctor, "Selamat pagi, ada keluhan apa hari ini?"},
		{consult.SpeakerPatient, c.keluhan},
		{consult.SpeakerDoctor, "Ada riwayat penyakit atau keluhan lain yang menyertai?"},
		{consult.SpeakerPatient, c.riwayat},
		{consult.SpeakerDoctor, exam},
		{consult.SpeakerDoctor, plan},
	}
	for _, entry := range extraCodes {
		statement := "Diagnosis simulasi: " + entry.finding + "."
		if entry.system == "ICD9CM" {
			statement = "Tindakan yang sudah dilakukan dalam simulasi: " + entry.finding + "."
		}
		texts = append(texts, struct{ speaker, text string }{consult.SpeakerDoctor, statement})
	}
	segs := make([]consult.Segment, len(texts))
	at := 0
	for i, t := range texts {
		dur := 2000 + 70*len(t.text)
		segs[i] = consult.Segment{Idx: i, StartMs: at, EndMs: at + dur, Speaker: t.speaker, Text: t.text}
		at += dur + 600
	}
	days := 30
	if d, err := repo.ClientRetentionDays(ctx, clientID); err != nil {
		return err
	} else if d != nil {
		days = *d
	}
	ae := auditlog.System(clientID).Entry("audio.deleted")
	ae.After = map[string]any{"files": 0}
	tid, err := repo.SaveTranscript(ctx, consult.NewTranscript{ClientID: clientID, SessionID: s.ID, Model: "contoh-seed", Language: "id", Segments: segs,
		PurgeAfter: time.Now().Add(time.Duration(days) * 24 * time.Hour), AudioDeleted: true}, ae)
	if err != nil {
		return err
	}

	item := func(field, status, teks, evidence string, seg int) consult.Item {
		return consult.Item{Field: field, Status: status, Teks: teks, Evidence: evidence, SegmentIdxs: []int{seg}, StartMs: segs[seg].StartMs, EndMs: segs[seg].EndMs,
			Verdict: consult.VerdictAccepted, Reasons: []string{}}
	}
	const pasien, dokter, rencana = "dilaporkan_pasien", "dinyatakan_dokter", "direncanakan"
	items := []consult.Item{
		item("keluhan_utama", pasien, strings.TrimSuffix(c.keluhan, "."), c.keluhan, 1),
		item("riwayat", pasien, strings.TrimSuffix(c.riwayat, "."), c.riwayat, 3),
		item("tanda_vital", dokter, strings.TrimSuffix(c.vital, "."), c.vital, 4),
		item("pemeriksaan_fisik", dokter, strings.TrimSuffix(c.fisik, "."), c.fisik, 4),
		item("diagnosis", dokter, capFirst(c.dx), diagnosis, 5),
		item("obat", rencana, capFirst(c.obat)+" "+c.dosis, "Saya resepkan "+c.obat+" "+c.dosis+".", 5),
		item("edukasi", rencana, strings.TrimSuffix(c.edukasi, "."), c.edukasi, 5),
		item("rencana", rencana, strings.TrimSuffix(c.rencana, "."), c.rencana, 5),
	}
	items[5].Nama, items[5].Dosis = capFirst(c.obat), c.dosis
	for i := range items {
		items[i].Seq = i
	}
	conf := 0.88
	codesSeed := []consult.NewSuggestion{{ItemIndex: 4, System: "ICD10", SystemVersion: "2019", SuggestedCode: c.icd, SuggestedDisplay: c.icdDisplay, Confidence: &conf,
		State: consult.CodeStateSuggested, Candidates: []consult.Candidate{{Code: c.icd, Display: c.icdDisplay, Sim: 0.88}, {Code: c.icdAlt, Display: c.altDsp, Sim: 0.71}}}}
	soap := []consult.NewSentence{
		{Section: "S", Idx: 0, Text: "Pasien mengeluh: " + c.keluhan, EvidenceItemIndexes: []int{0}},
		{Section: "S", Idx: 1, Text: "Riwayat: " + c.riwayat, EvidenceItemIndexes: []int{1}},
		{Section: "O", Idx: 0, Text: c.vital, EvidenceItemIndexes: []int{2}},
		{Section: "O", Idx: 1, Text: c.fisik, EvidenceItemIndexes: []int{3}},
		{Section: "A", Idx: 0, Text: capFirst(c.dx) + ".", EvidenceItemIndexes: []int{4}},
		{Section: "P", Idx: 0, Text: capFirst(c.obat) + " " + c.dosis + ".", EvidenceItemIndexes: []int{5}},
		{Section: "P", Idx: 1, Text: c.edukasi, EvidenceItemIndexes: []int{6}},
		{Section: "P", Idx: 2, Text: c.rencana, EvidenceItemIndexes: []int{7}},
	}
	if len(extraCodes) > 0 {
		codesSeed[0].SystemVersion = "2010-demo-subset"
		codesSeed[0].Confidence = nil
		codesSeed[0].Candidates = codesSeed[0].Candidates[:1]
	}
	diagnoses, procedures := 1, 4
	for i, entry := range extraCodes {
		field, section, index := "diagnosis", "A", diagnoses
		if entry.system == "ICD9CM" {
			field, section, index = "tindakan", "P", procedures
			procedures++
		} else {
			diagnoses++
		}
		n := len(items)
		items = append(items, item(field, dokter, entry.finding, texts[6+i].text, 6+i))
		items[n].Seq = n
		codesSeed = append(codesSeed, consult.NewSuggestion{ItemIndex: n, System: entry.system, SystemVersion: "2010-demo-subset",
			SuggestedCode: entry.code, SuggestedDisplay: entry.display, State: consult.CodeStateSuggested,
			Candidates: []consult.Candidate{{Code: entry.code, Display: entry.display, Sim: 1}}})
		soap = append(soap, consult.NewSentence{Section: section, Idx: index, Text: texts[6+i].text, EvidenceItemIndexes: []int{n}})
	}
	ai := auditlog.Actor{Type: auditlog.ActorAI, ClientID: clientID}.Entry("soap.ai_generated")
	if err := repo.SaveAnalysis(ctx, consult.AnalysisResult{ClientID: clientID, SessionID: s.ID, TranscriptID: tid, Model: "contoh-seed", PromptVersion: "seed",
		ParseAttempts: 1, Items: items, Codes: codesSeed, SOAP: soap}, ai); err != nil {
		return err
	}
	for _, k := range consult.JobKinds {
		if err := repo.SetJob(ctx, s.ID, k, consult.JobSucceeded, ""); err != nil {
			return err
		}
	}
	if err := repo.SetStatus(ctx, s.ID, consult.StatusReview); err != nil {
		return err
	}
	if stage == consult.StatusReview {
		return nil
	}

	// Disetujui: dokter memilih kode saran, menyimpan versi dokter dari draf AI, lalu menyetujuinya.
	codes, err := repo.Codes(ctx, s.ID)
	if err != nil {
		return err
	}
	for _, cs := range codes {
		ce := actor.Entry("code.set")
		ce.SessionID = s.ID
		if err := repo.SetFinalCode(ctx, cs.ID, cs.SuggestedCode, cs.SuggestedDisplay, userID, ce); err != nil {
			return err
		}
	}
	draft, err := repo.LatestSOAP(ctx, s.ID)
	if err != nil {
		return err
	}
	if draft == nil {
		return fmt.Errorf("draf SOAP tidak tersimpan")
	}
	se := actor.Entry("soap.edit")
	se.SessionID = s.ID
	note, err := repo.SaveSOAP(ctx, clientID, s.ID, userID, draft.Sentences, se)
	if err != nil {
		return err
	}
	pe := actor.Entry("soap.approve")
	pe.SessionID, pe.Entity, pe.EntityID, pe.After = s.ID, "soap_note", note.ID.String(), map[string]any{"flagged_acknowledged": 0}
	if err := repo.Approve(ctx, s.ID, note.ID, userID, pe); err != nil {
		return err
	}
	if stage == consult.StatusApproved {
		return nil
	}

	ok := 200
	sub := actor.Entry("simrs.submit")
	sub.SessionID, sub.After = s.ID, map[string]any{"ok": true, "error_code": nil}
	_, err = repo.RecordSubmission(ctx, consult.NewSubmission{ClientID: clientID, SessionID: s.ID, SOAPID: note.ID, Adapter: "internal", OK: true, ResponseCode: &ok}, sub)
	return err
}
