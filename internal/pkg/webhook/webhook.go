// Package webhook mengirim notifikasi bertanda tangan ke server RS. Payload tanpa data klinis: hanya id sesi, status,
// dan status job. Tanda tangan: HMAC-SHA256(rahasia RS, "<timestamp>.<body>") pada header X-MedVoice-Signature.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"medvoice-server/internal/pkg/apikey"
)

type Event struct {
	Event     string            `json:"event"`
	SessionID string            `json:"session_id"`
	Status    string            `json:"status"`
	Jobs      map[string]string `json:"jobs"`
}

type Sender struct {
	http *http.Client
	now  func() time.Time
}

func NewSender(timeout time.Duration) *Sender {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Sender{http: &http.Client{Timeout: timeout}, now: time.Now}
}

// Send mengirim satu event. Galat dikembalikan dengan kode singkat (tanpa isi respons).
func (s *Sender) Send(ctx context.Context, url, secret string, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return errors.New("encode")
	}
	ts := strconv.FormatInt(s.now().Unix(), 10)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return errors.New("request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MedVoice-Event", ev.Event)
	req.Header.Set("X-MedVoice-Timestamp", ts)
	req.Header.Set("X-MedVoice-Signature", apikey.SignWebhook(secret, ts, body))
	resp, err := s.http.Do(req)
	if err != nil {
		return errors.New("connect")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("http_%d", resp.StatusCode)
	}
	return nil
}
