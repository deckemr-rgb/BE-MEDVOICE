package simrs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func fixtureBinding() RefBinding {
	return RefBinding{
		ClientID: uuid.New(), NoRawat: "FIKTIF-01", DoctorSimrsID: "D-FIKTIF",
		Refs: Refs{Patient: "Patient/fiktif", Encounter: "Encounter/fiktif", Practitioner: "Practitioner/fiktif", Organization: "Organization/fiktif"},
	}
}

func TestRefsResolverSeparatesTenantAndDoctor(t *testing.T) {
	binding := fixtureBinding()
	resolve, err := NewRefsResolver([]RefBinding{binding})
	require.NoError(t, err)
	ctx := WithClient(t.Context(), binding.ClientID)
	references, err := resolve(ctx, " FIKTIF-01 ", binding.DoctorSimrsID)
	require.NoError(t, err)
	require.NotNil(t, references)
	require.Equal(t, binding.Refs, *references)
	references.Patient = "Patient/berubah"
	again, err := resolve(ctx, binding.NoRawat, binding.DoctorSimrsID)
	require.NoError(t, err)
	require.Equal(t, binding.Refs, *again)
	for _, other := range []context.Context{t.Context(), WithClient(t.Context(), uuid.New())} {
		got, err := resolve(other, binding.NoRawat, binding.DoctorSimrsID)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	got, err := resolve(ctx, binding.NoRawat, "D-LAIN")
	require.NoError(t, err)
	require.Nil(t, got)
	_, err = NewRefsResolver([]RefBinding{binding, binding})
	require.ErrorContains(t, err, "refs_duplicate_binding")
	binding.Refs.Patient = "Practitioner/fiktif"
	_, err = NewRefsResolver([]RefBinding{binding})
	require.ErrorContains(t, err, "refs_invalid_binding")
}

func TestSatuSehatLocalTransportAndFixtureGuard(t *testing.T) {
	binding := fixtureBinding()
	resolve, err := NewRefsResolver([]RefBinding{binding})
	require.NoError(t, err)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/oauth/accesstoken":
			if r.Method != http.MethodPost || r.URL.Query().Get("grant_type") != "client_credentials" || r.ParseForm() != nil || r.Form.Get("client_id") != "client-fiktif" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"access_token":"token-fiktif"}`)
		case "/fhir":
			var bundle struct {
				Type string `json:"type"`
			}
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer token-fiktif" ||
				r.Header.Get("X-Idempotency-Key") != "uji-fiktif" || json.NewDecoder(r.Body).Decode(&bundle) != nil || bundle.Type != "transaction" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	adapter := NewSatuSehat(SatuSehatConfig{
		BaseURL: server.URL + "/fhir", AuthURL: server.URL + "/oauth",
		ClientID: "client-fiktif", ClientSecret: "rahasia-fiktif", Refs: resolve,
	})
	ctx := WithClient(t.Context(), binding.ClientID)
	request := SubmitRequest{NoRawat: binding.NoRawat, DoctorSimrsID: binding.DoctorSimrsID,
		IdempotencyKey: "uji-fiktif", SOAP: SOAPPayload{S: []string{"Percakapan fiktif."}}}
	result, err := adapter.SubmitSOAP(ctx, request)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Equal(t, int32(2), calls.Load())
	request.SOAP.Codes = []Code{{System: "ICD10", Code: "FAKE-ICD10-001"}}
	result, err = adapter.SubmitSOAP(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "fixture_code_forbidden", result.ErrorCode)
	require.Equal(t, int32(2), calls.Load())
}
