package audit

import (
	"time"

	"github.com/google/uuid"
)

// SessionEntryResponse: jejak satu sesi (untuk integrasi SIMRS dan UI dokter).
type SessionEntryResponse struct {
	At        time.Time      `json:"at"`
	ActorType string         `json:"actor_type" enums:"user,api_client,system,ai"`
	ActorID   string         `json:"actor_id,omitempty"`
	Action    string         `json:"action" example:"soap.approve"`
	Entity    string         `json:"entity,omitempty"`
	EntityID  string         `json:"entity_id,omitempty"`
	After     map[string]any `json:"after,omitempty"`
}

// ItemResponse: baris halaman log audit admin RS, sudah berlabel bahasa Indonesia.
type ItemResponse struct {
	ID        int64      `json:"id"`
	At        time.Time  `json:"at"`
	ActorType string     `json:"actor_type" example:"pengguna"`
	Actor     string     `json:"actor" example:"dr. Budi"`
	Action    string     `json:"action" example:"soap.approve"`
	Label     string     `json:"label" example:"SOAP disetujui dokter"`
	Entity    string     `json:"entity,omitempty"`
	IP        string     `json:"ip,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	SessionID *uuid.UUID `json:"session_id,omitempty"`
}

type ListResponse struct {
	Total int64          `json:"total"`
	Items []ItemResponse `json:"items"`
}

type WebhookLogItem struct {
	At        time.Time  `json:"at"`
	OK        bool       `json:"ok"`
	SessionID *uuid.UUID `json:"session_id,omitempty"`
	Event     string     `json:"event,omitempty"`
	Attempt   any        `json:"attempt,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type WebhookLogResponse struct {
	Items []WebhookLogItem `json:"items"`
}
