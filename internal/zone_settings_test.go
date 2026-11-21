package internal

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestPatchZoneSettingsRejectsInvalidFieldsBeforeHTTP(t *testing.T) {
	client := &Client{exchange: func(context.Context, abi.HTTPRequest) (Response, error) {
		t.Fatal("unexpected upstream request")
		return Response{}, nil
	}}
	invalid, increase, empty := "INVALID", "INCREASE", ""
	for _, patch := range []connector.ZoneSettingsPatch{
		{Set: map[string]connector.SettingValue{"unknown": {String: &increase}}},
		{Set: map[string]connector.SettingValue{soaEditAPIKey: {String: &invalid}}},
		{Set: map[string]connector.SettingValue{soaEditAPIKey: {String: &empty}}},
		{Set: map[string]connector.SettingValue{soaEditAPIKey: {String: &increase}}, Reset: []string{soaEditAPIKey}},
		{Reset: []string{soaEditKey, soaEditKey}},
	} {
		if err := client.PatchZoneSettings(t.Context(), "example.test.", patch); !errors.Is(err, connector.ErrValidation) {
			t.Fatalf("PatchZoneSettings() = %v, want validation failure", err)
		}
	}
	if err := client.PatchZoneSettings(t.Context(), "example.test.", connector.ZoneSettingsPatch{}); err != nil {
		t.Fatalf("empty patch: %v", err)
	}
}

func TestPatchZoneSettingsChecksCapabilitiesAndConfirmsWrite(t *testing.T) {
	for _, test := range []struct {
		name      string
		config    string
		persisted bool
		want      error
		writes    int
	}{
		{name: "BIND without metadata database", config: `[{"name":"launch","value":"bind"}]`, want: connector.ErrUnsupported},
		{name: "BIND hybrid", config: `[{"name":"launch","value":"bind"},{"name":"bind-dnssec-db","value":"metadata.sqlite"},{"name":"bind-hybrid","value":"yes"}]`, want: connector.ErrUnsupported},
		{name: "BIND with metadata database", config: `[{"name":"launch","value":"bind"},{"name":"bind-dnssec-db","value":"metadata.sqlite"}]`, persisted: true, writes: 1},
		{name: "SQL acknowledges but ignores update", config: `[{"name":"launch","value":"gsqlite3"}]`, want: connector.ErrUnavailable, writes: 1},
		{name: "SQL persists update", config: `[{"name":"launch","value":"gsqlite3"}]`, persisted: true, writes: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			written, zoneReads := 0, 0
			exchange := func(_ context.Context, request abi.HTTPRequest) (Response, error) {
				switch {
				case slices.Equal(request.Parts, []string{"api", "v1", "servers", "fixture", "config"}) && request.Method == http.MethodGet:
					return Response{StatusCode: http.StatusOK, Body: []byte(test.config)}, nil
				case !slices.Equal(request.Parts, []string{"api", "v1", "servers", "fixture", "zones", "example.test."}):
					t.Fatalf("unexpected request path: %v", request.Parts)
				case request.Method == http.MethodGet && request.Query.Get("rrsets") == "false":
					zoneReads++
					setting := "DEFAULT"
					if written != 0 && test.persisted {
						setting = "INCREASE"
					}
					return Response{StatusCode: http.StatusOK, Body: []byte(`{"id":"example.test.","name":"example.test.","kind":"Native","soa_edit_api":"` + setting + `"}`)}, nil
				case request.Method == http.MethodPut:
					written++
					if string(request.Body) != `{"soa_edit_api":"INCREASE"}` {
						t.Fatalf("settings body = %s", request.Body)
					}
					return Response{StatusCode: http.StatusNoContent}, nil
				default:
					t.Fatalf("unexpected request: %v %v", request.Method, request.Parts)
				}
				return Response{}, nil
			}
			_, err := Dispatch(t.Context(), abi.Request{
				Operation: abi.PatchZoneSettings, ZoneID: "example.test.",
				Settings: map[string]string{baseURLKey: "https://dns.example.test/", serverIDKey: "fixture"},
				Input:    []byte(`{"Set":{"soa_edit_api":{"String":"INCREASE"}}}`),
			}, exchange)
			if !errors.Is(err, test.want) || written != test.writes || zoneReads != 1+test.writes {
				t.Fatalf("PatchZoneSettings() = %v after %d reads and %d writes, want %v and %d writes", err, zoneReads, written, test.want, test.writes)
			}
		})
	}
}
