package internal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestCreateZoneMapsPublicKindAndReturnsCurrentZone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/api/v1/servers/localhost/zones" {
			t.Fatalf("request = %s %s", request.Method, request.URL.Path)
		}
		var body map[string]interface{}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if body["kind"] != "Master" || body["name"] != "example.org." {
			t.Fatalf("request body = %#v", body)
		}
		if body["soa_edit_api"] != "INCREASE" || body["soa_edit"] != "NONE" || body["dnssec"] != true {
			t.Fatalf("zone creation settings = %#v", body)
		}
		_, _ = writer.Write([]byte(`{"id":"example.org.","name":"example.org.","kind":"Master","rrsets":[]}`))
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	zone, err := client.CreateZone(context.Background(), connector.ZoneCreateInput{Name: "example.org.", Kind: "primary", Settings: map[string][]string{
		zoneNameserversKey: {"ns1.example.org."},
		soaEditAPIKey:      {"INCREASE"},
		soaEditKey:         {"NONE"},
		zoneDNSSECKey:      {"true"},
	}})
	if err != nil {
		t.Fatalf("CreateZone() error = %v", err)
	}
	if zone.Kind != "primary" || zone.ID != "example.org." {
		t.Fatalf("zone = %+v", zone)
	}
}

func TestCreateSecondaryVerifiesReturnedSources(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		want         error
	}{
		{"normalized", `"kind":"Slave","masters":["[2001:db8::1]:5353","192.0.2.53:53"]`, nil},
		{"missing", `"kind":"Slave"`, connector.ErrMalformed},
		{"partial", `"kind":"Slave","masters":["192.0.2.53"]`, connector.ErrMalformed},
		{"different", `"kind":"Slave","masters":["192.0.2.53","[2001:db8::1]:53"]`, connector.ErrMalformed},
		{"wrong role", `"kind":"Master"`, connector.ErrMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := Client{exchange: func(_ context.Context, req abi.HTTPRequest) (Response, error) {
				calls++
				var body zoneCreateWire
				if req.Method != http.MethodPost || json.Unmarshal(req.Body, &body) != nil ||
					body.Kind != "Slave" || len(body.Masters) != 2 || body.Masters[0] != "192.0.2.53" ||
					body.Masters[1] != "[2001:db8::1]:5353" || body.Nameservers != nil {
					t.Fatal("expected a single secondary creation with both masters")
				}
				return Response{StatusCode: http.StatusCreated, Body: []byte(`{"id":"opaque","name":"example.org.","rrsets":[],` + tc.result + `}`)}, nil
			}}
			_, err := client.CreateZone(t.Context(), connector.ZoneCreateInput{
				Name: "example.org.", Kind: "secondary",
				Settings: map[string][]string{"transfer_primaries": {"192.0.2.53", "[2001:db8::1]:5353"}},
			})
			if !errors.Is(err, tc.want) || calls != 1 {
				t.Fatalf("CreateZone() error = %v, calls = %d", err, calls)
			}
		})
	}
}

func TestUpdateAndDeleteZoneUseOneWriteEach(t *testing.T) {
	methods := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/config") {
			_, _ = writer.Write([]byte(`[{"name":"launch","value":"gsqlite3"}]`))
			return
		}
		if request.Method == http.MethodGet && request.URL.Query().Get("rrsets") == "false" {
			_, _ = writer.Write([]byte(`{"id":"example.org.","name":"example.org.","kind":"Native"}`))
			return
		}
		methods = append(methods, request.Method)
		if request.Method == http.MethodPut {
			var body map[string]interface{}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatalf("decode update request: %v", err)
			}
			if body["kind"] != "Master" {
				t.Fatalf("update request body = %#v", body)
			}
			if _, present := body["nameservers"]; present {
				t.Fatalf("update request unexpectedly included nameservers: %#v", body)
			}
			_, _ = writer.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	client, err := NewClient(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	kind := "primary"
	if _, err := client.UpdateZone(context.Background(), "example.org.", connector.ZoneUpdateInput{Kind: kind}); err != nil {
		t.Fatalf("UpdateZone() error = %v", err)
	}
	if err := client.DeleteZone(context.Background(), "example.org."); err != nil {
		t.Fatalf("DeleteZone() error = %v", err)
	}
	if len(methods) != 2 || methods[0] != http.MethodPut || methods[1] != http.MethodDelete {
		t.Fatalf("methods = %v", methods)
	}
}

func TestSecondaryKindOnlyUpdateNeverWrites(t *testing.T) {
	for _, kind := range []string{"Native", "Master", "Slave"} {
		t.Run(kind, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected upstream %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "test.", "name": "test.", "kind": kind})
			}))
			defer upstream.Close()
			client, err := NewClient(Config{BaseURL: upstream.URL})
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.UpdateZone(t.Context(), "test.", connector.ZoneUpdateInput{Kind: "secondary"})
			if result.Attempted || result.Previous == nil {
				t.Fatalf("kind-only change lost prior state or attempted a write: %+v", result)
			}
			if kind == "Slave" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, connector.ErrUnsupported) || !strings.Contains(connector.ErrorDetail(err), "transfer primaries") {
				t.Fatalf("conversion without transfer primaries: %v", err)
			}
		})
	}
}
