package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestDiscoveryReportsConnectionCatalogAndZoneApplicability(t *testing.T) {
	base := "/api/v1/servers/localhost"
	mux := http.NewServeMux()
	mux.HandleFunc(base, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"daemon_type":"authoritative","version":"5.1.0"}`))
	})
	mux.HandleFunc(base+"/config", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"name":"launch","value":"gsqlite3"}]`))
	})
	tests := []struct {
		name    string
		kind    string
		masters []string
		inspect bool
		actions []connector.ZoneAction
	}{
		{"native", "Native", nil, true, []connector.ZoneAction{connector.ActionRectify}},
		{"primary", "Master", nil, true, []connector.ZoneAction{connector.ActionRectify, connector.ActionNotify}},
		{"secondary", "Slave", []string{"192.0.2.53"}, true, []connector.ZoneAction{connector.ActionAXFR}},
		{"without-primaries", "Slave", []string{}, false, nil},
	}
	for _, test := range tests {
		id := test.name + ".example."
		mux.HandleFunc(base+"/zones/"+id, func(w http.ResponseWriter, _ *http.Request) {
			response := map[string]any{"id": id, "name": id, "kind": test.kind, "masters": test.masters, "rrsets": []any{}}
			if test.inspect {
				response["dnssec"] = false
			}
			_ = json.NewEncoder(w).Encode(response)
		})
	}
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	client, err := NewClient(Config{BaseURL: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	server, err := client.Capabilities(t.Context())
	if err != nil || server.Provider != providerID || server.RecordModel != connector.RecordModelRRsets || len(server.ZoneKinds) != 3 ||
		!slices.Contains(server.RecordTypes, "AAAA") || !server.CustomRecordTypes ||
		!server.DNSSEC.Inspect || !server.DNSSEC.KeyMetadata || server.DNSSEC.Signing != connector.SigningUnknown || len(server.Actions) != 3 {
		t.Fatalf("Capabilities() = %+v, %v", server, err)
	}
	secondary := server.ZoneKinds[2]
	if secondary.ID != "secondary" || len(secondary.Fields) != 3 ||
		secondary.Fields[0].Key != zoneTransferPrimariesKey || !secondary.Fields[0].Required {
		t.Fatalf("secondary creation fields = %+v", secondary.Fields)
	}
	for _, kind := range server.ZoneKinds {
		for _, key := range []string{soaEditAPIKey, soaEditKey} {
			if !slices.ContainsFunc(kind.Fields, func(field connector.ZoneCreationField) bool {
				return field.Key == key && !field.Required
			}) {
				t.Fatalf("%s creation does not advertise optional %s", kind.ID, key)
			}
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			zone, err := client.GetZone(t.Context(), test.name+".example.")
			caps := zone.Capabilities
			write := test.kind != "Slave"
			if err != nil || caps == nil || caps.DNSSEC.Inspect != test.inspect ||
				caps.DNSSEC.KeyMetadata != test.inspect || caps.WriteRRsets != write || caps.EditSOA != write || !caps.DeleteZone ||
				caps.RecordComments != write || !caps.ViewSOA || !slices.Contains(caps.ManagedRecordTypes, "DNSKEY") ||
				!slices.Equal(caps.Actions, test.actions) {
				t.Fatalf("GetZone() capabilities = %+v, %v", caps, err)
			}
			if write && (len(caps.RecordOptions) != 1 || !slices.Equal(caps.RecordTypes, server.RecordTypes)) ||
				!write && (len(caps.RecordOptions) != 0 || len(caps.RecordTypes) != 0 || caps.CustomRecordTypes || caps.TTL != nil) {
				t.Fatalf("unexpected record settings for %s: %+v", test.kind, caps)
			}
			metadata, err := client.GetZoneMetadata(t.Context(), test.name+".example.")
			if err != nil || !slices.Equal(metadata.Actions, caps.Actions) {
				t.Fatalf("GetZoneMetadata() actions = %v, %v; want %v", metadata.Actions, err, caps.Actions)
			}
		})
	}
}

func TestZoneCreationOffersDNSSECWhenSigningIsSupported(t *testing.T) {
	for _, signing := range []connector.SigningCapability{connector.SigningSupported, connector.SigningUnsupported, connector.SigningUnknown} {
		for _, kind := range zoneKindOptions(backendFeatures{Signing: signing}) {
			advertised := slices.ContainsFunc(kind.Fields, func(field connector.ZoneCreationField) bool {
				return field.Key == zoneDNSSECKey
			})
			if advertised != (signing == connector.SigningSupported) {
				t.Fatalf("%s discovery with signing %s: DNSSEC offered = %t", kind.ID, signing, advertised)
			}
		}
	}
}

func TestDiscoveryDisablesWritesWhenBackendCannotBeConfirmed(t *testing.T) {
	const base = "/api/v1/servers/localhost"
	for _, test := range []struct {
		name   string
		status int
		config string
	}{
		{"BIND", http.StatusOK, `[{"name":"launch","value":"bind"}]`},
		{"mixed", http.StatusOK, `[{"name":"launch","value":"gsqlite3, bind"}]`},
		{"unknown", http.StatusOK, `[{"name":"launch","value":"remote"}]`},
		{"missing launch", http.StatusOK, `[]`},
		{"unavailable", http.StatusForbidden, `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc(base, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"daemon_type":"authoritative","version":"5.1.0"}`))
			})
			mux.HandleFunc(base+"/config", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.config))
			})
			mux.HandleFunc(base+"/zones/example.test.", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"id":"example.test.","name":"example.test.","kind":"Master","dnssec":false,"rrsets":[],"soa_edit_api":"DEFAULT"}`))
			})
			upstream := httptest.NewServer(mux)
			t.Cleanup(upstream.Close)
			client, err := NewClient(Config{BaseURL: upstream.URL})
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := client.Capabilities(t.Context())
			if err != nil || len(catalog.ZoneKinds) != 0 || catalog.CustomRecordTypes {
				t.Fatalf("Capabilities() = %+v, %v", catalog, err)
			}
			zone, err := client.GetZone(t.Context(), "example.test.")
			caps := zone.Capabilities
			if err != nil || zone.ID != "example.test." || caps == nil {
				t.Fatalf("GetZone() = %+v, %v", zone, err)
			}
			if caps.WriteRRsets || caps.EditSOA || caps.DeleteZone || caps.RecordComments || len(caps.RecordOptions) != 0 ||
				len(caps.Settings) != 1 || !caps.Settings[0].ReadOnly || caps.Settings[0].Resettable || len(caps.UpdateZoneKinds) != 0 ||
				!caps.DNSSEC.Inspect || caps.DNSSEC.Signing != connector.SigningUnsupported ||
				!slices.Equal(caps.Actions, []connector.ZoneAction{connector.ActionNotify}) {
				t.Fatalf("read-only zone capabilities = %+v", caps)
			}
			metadata, err := client.GetZoneMetadata(t.Context(), "example.test.")
			if err != nil || !slices.Equal(metadata.Actions, caps.Actions) || metadata.DNSSEC == nil || *metadata.DNSSEC {
				t.Fatalf("read-only zone metadata = %+v, %v", metadata, err)
			}
		})
	}
}

func TestLMDBCommentsFollowPowerDNSVersion(t *testing.T) {
	for _, test := range []struct {
		version  string
		comments bool
		probes   int
	}{
		{"5.0.0", false, 1},
		{"5.1.0", true, 1},
		{"5.invalid", false, 2},
		{"unavailable", false, 2},
	} {
		t.Run(test.version, func(t *testing.T) {
			var configReads, versionReads int
			var flags json.RawMessage
			for _, id := range []string{"example.test.", "sibling.test."} {
				value, err := Dispatch(t.Context(), abi.Request{Operation: abi.GetZone, ZoneID: id, Input: flags}, func(_ context.Context, req abi.HTTPRequest) (Response, error) {
					var body string
					switch {
					case len(req.Parts) == 4:
						versionReads++
						if test.version == "unavailable" {
							return Response{StatusCode: http.StatusServiceUnavailable}, nil
						}
						body = fmt.Sprintf(`{"daemon_type":"authoritative","version":%q}`, test.version)
					case req.Parts[4] == "config":
						configReads++
						body = `[{"name":"launch","value":"lmdb"}]`
					default:
						body = fmt.Sprintf(`{"id":%q,"name":%q,"kind":"Native","rrsets":[]}`, id, id)
					}
					return Response{StatusCode: http.StatusOK, Body: []byte(body)}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				detail := value.(abi.ZoneDetail)
				if caps := detail.Capabilities; caps == nil || !caps.WriteRRsets || caps.RecordComments != test.comments {
					t.Fatalf("LMDB zone capabilities = %+v", caps)
				}
				flags = detail.BackendFeatures
			}
			if configReads != test.probes || versionReads != test.probes {
				t.Fatalf("config and version reads = %d, %d, want %d each", configReads, versionReads, test.probes)
			}
		})
	}
}
