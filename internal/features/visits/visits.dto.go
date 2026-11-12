package visits

import (
	"time"

	"github.com/google/uuid"
)

type UnitRequest struct {
	Name string `json:"name" binding:"required,max=80" example:"Poli Penyakit Dalam"`
}

// UnitPatch: hanya field yang dikirim yang berubah.
type UnitPatch struct {
	Name   *string `json:"name" binding:"omitempty,max=80"`
	Active *bool   `json:"active"`
}

type UnitResponse struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Active bool      `json:"active"`
}

type UnitListResponse struct {
	Total int            `json:"total"`
	Items []UnitResponse `json:"items"`
}

type DoctorListResponse struct {
	Total int      `json:"total"`
	Items []Doctor `json:"items"`
}

type EntryRequest struct {
	NoRawat  string    `json:"no_rawat" binding:"required,max=100" example:"2026/11/12/0001"`
	UnitID   uuid.UUID `json:"unit_id" binding:"required"`
	DoctorID uuid.UUID `json:"doctor_id" binding:"required"`
	// VisitDate kosong = hari ini (zona waktu RS).
	VisitDate   string `json:"visit_date" binding:"max=10" example:"2026-11-12"`
	VisitTime   string `json:"visit_time" binding:"max=5" example:"08:20"`
	PatientName string `json:"patient_name" binding:"required,max=200"`
	PatientRM   string `json:"patient_rm" binding:"required,max=40" example:"00-12-45-88"`
	Sex         string `json:"sex" binding:"required" enums:"L,P"`
	BirthDate   string `json:"birth_date" binding:"required,max=10" example:"1974-03-02"`
	Complaint   string `json:"complaint" binding:"max=300"`
	// State kosong = menunggu.
	State string `json:"state" enums:"menunggu,belum_hadir,batal"`
}

// EntryPatch: hanya field yang dikirim yang berubah. Nomor rawat tidak bisa diubah (menjadi kunci sesi konsultasi).
type EntryPatch struct {
	UnitID      *uuid.UUID `json:"unit_id"`
	DoctorID    *uuid.UUID `json:"doctor_id"`
	VisitDate   *string    `json:"visit_date" binding:"omitempty,max=10"`
	VisitTime   *string    `json:"visit_time" binding:"omitempty,max=5"`
	PatientName *string    `json:"patient_name" binding:"omitempty,max=200"`
	PatientRM   *string    `json:"patient_rm" binding:"omitempty,max=40"`
	Sex         *string    `json:"sex"`
	BirthDate   *string    `json:"birth_date" binding:"omitempty,max=10"`
	Complaint   *string    `json:"complaint" binding:"omitempty,max=300"`
	State       *string    `json:"state"`
}

type EntryQuery struct {
	Date     string
	UnitID   string
	DoctorID string
}

type EntryResponse struct {
	ID          uuid.UUID `json:"id"`
	NoRawat     string    `json:"no_rawat"`
	UnitID      uuid.UUID `json:"unit_id"`
	Unit        string    `json:"unit"`
	DoctorID    uuid.UUID `json:"doctor_id"`
	Doctor      string    `json:"doctor"`
	VisitDate   string    `json:"visit_date"`
	VisitTime   string    `json:"visit_time,omitempty"`
	PatientName string    `json:"patient_name"`
	PatientRM   string    `json:"patient_rm"`
	Sex         string    `json:"sex" enums:"L,P"`
	BirthDate   string    `json:"birth_date"`
	// Age: umur dalam tahun pada tanggal kunjungan.
	Age       int    `json:"age"`
	Complaint string `json:"complaint,omitempty"`
	State     string `json:"state" enums:"menunggu,belum_hadir,batal"`
}

type EntryListResponse struct {
	Date  string          `json:"date"`
	Total int             `json:"total"`
	Items []EntryResponse `json:"items"`
}

// SyncItem: satu kunjungan dari SIMRS. Unit dirujuk menurut nama (dibuat bila belum ada), dokter menurut kode SIMRS-nya
// (harus sudah menjadi pengguna RS ini).
type SyncItem struct {
	NoRawat       string `json:"no_rawat" example:"2026/11/12/0001"`
	Unit          string `json:"unit" example:"Poli Umum"`
	DoctorSimrsID string `json:"doctor_simrs_id" example:"D-0001"`
	VisitDate     string `json:"visit_date" example:"2026-11-12"`
	VisitTime     string `json:"visit_time" example:"08:20"`
	PatientName   string `json:"patient_name"`
	PatientRM     string `json:"patient_rm"`
	Sex           string `json:"sex" enums:"L,P"`
	BirthDate     string `json:"birth_date" example:"1974-03-02"`
	Complaint     string `json:"complaint"`
	State         string `json:"state" enums:"menunggu,belum_hadir,batal"`
}

type SyncRequest struct {
	Items []SyncItem `json:"items" binding:"required,min=1"`
}

type SyncError struct {
	Index   int    `json:"index"`
	NoRawat string `json:"no_rawat"`
	Code    string `json:"code" example:"VISIT_DOCTOR_INVALID"`
	Message string `json:"message"`
}

type SyncResponse struct {
	Received int         `json:"received"`
	Saved    int         `json:"saved"`
	Errors   []SyncError `json:"errors"`
}

func toUnitResponse(u Unit) UnitResponse {
	return UnitResponse{ID: u.ID, Name: u.Name, Active: u.Active}
}

// ageOn menghitung umur (tahun penuh) pada tanggal on; tanggal yang tidak terbaca menghasilkan 0.
func ageOn(birth, on string) int {
	b, err1 := time.Parse(dateLayout, birth)
	d, err2 := time.Parse(dateLayout, on)
	if err1 != nil || err2 != nil || d.Before(b) {
		return 0
	}
	age := d.Year() - b.Year()
	if d.Month() < b.Month() || (d.Month() == b.Month() && d.Day() < b.Day()) {
		age--
	}
	return age
}

func toEntryResponse(e Entry) EntryResponse {
	return EntryResponse{ID: e.ID, NoRawat: e.NoRawat, UnitID: e.UnitID, Unit: e.UnitName, DoctorID: e.DoctorID, Doctor: e.DoctorName,
		VisitDate: e.VisitDate, VisitTime: e.VisitTime, PatientName: e.PatientName, PatientRM: e.PatientRM, Sex: e.Sex,
		BirthDate: e.BirthDate, Age: ageOn(e.BirthDate, e.VisitDate), Complaint: e.Complaint, State: e.State}
}
