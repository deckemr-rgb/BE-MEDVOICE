// Package apperror mendefinisikan error aplikasi yang dapat dipetakan ke status HTTP.
package apperror

import (
	"errors"
	"net/http"
)

type Kind int

const (
	KindInternal Kind = iota
	KindInvalid
	KindNotFound
	KindConflict
	KindUnauthorized
	KindForbidden
	KindTooManyRequests
	// KindUnavailable: dependensi (STT, LLM, SIMRS) tidak tersedia; klien dapat mencoba lagi atau beralih ke cara manual.
	KindUnavailable
	// KindBadGateway: sistem hilir (SIMRS) menolak permintaan.
	KindBadGateway
	KindPayloadTooLarge
	KindUnsupportedMedia
)

// Error membawa kode stabil (untuk klien/frontend) dan pesan yang aman ditampilkan.
type Error struct {
	Kind    Kind
	Code    string
	Message string
	Err     error
	// Details memuat rincian terstruktur yang aman ditampilkan.
	Details any
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Message + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// WithDetails mengembalikan salinan error dengan rincian terstruktur; error asli (variabel paket) tidak berubah.
func (e *Error) WithDetails(d any) *Error {
	c := *e
	c.Details = d
	return &c
}

func Invalid(code, msg string) *Error   { return &Error{Kind: KindInvalid, Code: code, Message: msg} }
func NotFound(code, msg string) *Error  { return &Error{Kind: KindNotFound, Code: code, Message: msg} }
func Conflict(code, msg string) *Error  { return &Error{Kind: KindConflict, Code: code, Message: msg} }
func Forbidden(code, msg string) *Error { return &Error{Kind: KindForbidden, Code: code, Message: msg} }
func Unauthorized(code, msg string) *Error {
	return &Error{Kind: KindUnauthorized, Code: code, Message: msg}
}
func TooManyRequests(code, msg string) *Error {
	return &Error{Kind: KindTooManyRequests, Code: code, Message: msg}
}
func Unavailable(code, msg string) *Error {
	return &Error{Kind: KindUnavailable, Code: code, Message: msg}
}
func BadGateway(code, msg string) *Error {
	return &Error{Kind: KindBadGateway, Code: code, Message: msg}
}
func PayloadTooLarge(code, msg string) *Error {
	return &Error{Kind: KindPayloadTooLarge, Code: code, Message: msg}
}
func UnsupportedMedia(code, msg string) *Error {
	return &Error{Kind: KindUnsupportedMedia, Code: code, Message: msg}
}

// From mengambil *Error dari rantai error; error lain dianggap internal.
func From(err error) *Error {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr
	}
	return &Error{Kind: KindInternal, Code: "INTERNAL_ERROR", Message: "terjadi kesalahan pada server", Err: err}
}

func HTTPStatus(kind Kind) int {
	switch kind {
	case KindInvalid:
		return http.StatusBadRequest
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindUnauthorized:
		return http.StatusUnauthorized
	case KindForbidden:
		return http.StatusForbidden
	case KindTooManyRequests:
		return http.StatusTooManyRequests
	case KindUnavailable:
		return http.StatusServiceUnavailable
	case KindBadGateway:
		return http.StatusBadGateway
	case KindPayloadTooLarge:
		return http.StatusRequestEntityTooLarge
	case KindUnsupportedMedia:
		return http.StatusUnsupportedMediaType
	default:
		return http.StatusInternalServerError
	}
}
