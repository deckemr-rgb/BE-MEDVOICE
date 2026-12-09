package simrs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RefsResolver mengembalikan referensi FHIR untuk no_rawat + dokter dari SIMRS; nil = tidak dikenal/tidak berhak.
type RefsResolver func(ctx context.Context, noRawat, doctorSimrsID string) (*Refs, error)

// SatuSehat: adapter FHIR SatuSehat. BELUM diuji terhadap server sungguhan; dipasang hanya bila dikonfigurasi.
type SatuSehat struct {
	baseURL, authURL       string
	clientID, clientSecret string
	refs                   RefsResolver
	http                   *http.Client
}

type SatuSehatConfig struct {
	BaseURL, AuthURL, ClientID, ClientSecret string
	Refs                                     RefsResolver
	Timeout                                  time.Duration
}

func NewSatuSehat(cfg SatuSehatConfig) *SatuSehat {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	return &SatuSehat{baseURL: strings.TrimRight(cfg.BaseURL, "/"), authURL: strings.TrimRight(cfg.AuthURL, "/"),
		clientID: cfg.ClientID, clientSecret: cfg.ClientSecret, refs: cfg.Refs, http: &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
}

func (*SatuSehat) Name() string { return "satusehat" }

func (s *SatuSehat) VerifyPatientAccess(ctx context.Context, doctorSimrsID, noRawat string) (bool, error) {
	if s.refs == nil {
		return false, nil
	}
	r, err := s.refs(ctx, noRawat, doctorSimrsID)
	if err != nil {
		return false, err
	}
	return r != nil, nil
}

func (s *SatuSehat) token(ctx context.Context) (string, error) {
	form := url.Values{"client_id": {s.clientID}, "client_secret": {s.clientSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.authURL+"/accesstoken?grant_type=client_credentials", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("auth_failed")
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil || out.AccessToken == "" {
		return "", errors.New("auth_decode")
	}
	return out.AccessToken, nil
}

func (s *SatuSehat) SubmitSOAP(ctx context.Context, req SubmitRequest) (SubmitResult, error) {
	if s.refs == nil {
		return SubmitResult{ErrorCode: "refs_unavailable"}, nil
	}
	refs, err := s.refs(ctx, req.NoRawat, req.DoctorSimrsID)
	if err != nil {
		return SubmitResult{}, err
	}
	if refs == nil {
		return SubmitResult{ErrorCode: "refs_unavailable"}, nil
	}
	bundle, err := BuildBundle(req.SOAP, *refs, time.Time{})
	if err != nil {
		if errors.Is(err, ErrFixtureCode) {
			return SubmitResult{ErrorCode: "fixture_code_forbidden"}, nil
		}
		return SubmitResult{ErrorCode: "refs_missing"}, nil
	}
	tok, err := s.token(ctx)
	if err != nil {
		return SubmitResult{ErrorCode: "satusehat_auth"}, nil
	}
	body, _ := json.Marshal(bundle)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL, bytes.NewReader(body))
	if err != nil {
		return SubmitResult{}, err
	}
	hr.Header.Set("Content-Type", "application/fhir+json")
	hr.Header.Set("Authorization", "Bearer "+tok)
	hr.Header.Set("X-Idempotency-Key", req.IdempotencyKey)
	resp, err := s.http.Do(hr)
	if err != nil {
		return SubmitResult{ErrorCode: "satusehat_connect"}, nil
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck
	status := resp.StatusCode
	ok := status >= 200 && status < 300
	res := SubmitResult{OK: ok, HTTPStatus: &status}
	if !ok {
		res.ErrorCode = "satusehat_rejected"
	}
	return res, nil
}
