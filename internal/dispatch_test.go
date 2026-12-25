package internal

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestDispatchPowerDNSOperation(t *testing.T) {
	settings := map[string]string{baseURLKey: "https://dns.example.test/", serverIDKey: "fixture"}
	calls := 0
	exchange := func(_ context.Context, req abi.HTTPRequest) (Response, error) {
		calls++
		if req.Method != http.MethodGet || !slices.Equal(req.Parts, []string{"api", "v1", "servers", "fixture"}) {
			t.Fatal("unexpected upstream probe route")
		}
		return Response{StatusCode: http.StatusOK, Body: []byte(`{"daemon_type":"authoritative","version":"5.1.0"}`)}, nil
	}
	result, err := Dispatch(t.Context(), abi.Request{Operation: abi.Describe}, nil)
	manifest, ok := result.(abi.Manifest)
	if err != nil || !ok || manifest.Description.ID != providerID {
		t.Fatalf("Describe result = %+v, %v", result, err)
	}
	if !slices.ContainsFunc(manifest.Description.ConnectionFields, func(field connector.ConnectionField) bool {
		return field.Key == "api_key" && field.Required && field.Secret && field.Editable && field.Default == ""
	}) {
		t.Fatal("Describe did not declare the editable API key as a required secret")
	}
	if limit := manifest.HTTP.DefaultRateLimit; limit == nil || limit.Rate != 100 || limit.Burst != 20 {
		t.Fatalf("unexpected PowerDNS default limit: %+v", limit)
	}
	if manifest.HTTP.URLSetting != "base_url" || manifest.HTTP.CASetting != "ca_bundle_pem" ||
		!slices.Equal(manifest.HTTP.Credentials, []abi.HTTPHeaderCredential{{Header: "X-API-Key", SecretField: "api_key"}}) {
		t.Fatal("Describe lost the PowerDNS HTTP binding")
	}
	result, err = Dispatch(t.Context(), abi.Request{Operation: abi.PrepareSettings, Settings: settings}, nil)
	prepared, ok := result.(connector.PreparedSettings)
	if err != nil || !ok || prepared.TargetKey != "https://dns.example.test\nfixture" {
		t.Fatalf("PrepareSettings result = %+v, %v", result, err)
	}
	result, err = Dispatch(t.Context(), abi.Request{Operation: abi.Probe, Settings: settings}, exchange)
	if err != nil || result != (connector.Profile{DaemonType: "Authoritative", Version: "5.1.0"}) {
		t.Fatalf("Probe result = %+v, %v", result, err)
	}
	if _, err := Dispatch(t.Context(), abi.Request{
		Operation: abi.CreateZone, Settings: settings, Input: []byte("{"),
	}, exchange); !errors.Is(err, connector.ErrValidation) {
		t.Fatalf("malformed CreateZone input = %v, want validation error", err)
	}
	if _, err := Dispatch(t.Context(), abi.Request{
		Operation: "unknown_operation", Settings: settings,
	}, exchange); !errors.Is(err, connector.ErrUnsupported) {
		t.Fatalf("unknown operation = %v, want unsupported", err)
	}
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want one probe request", calls)
	}
}

func TestDispatchRejectsCatalogMutationsBeforeWriting(t *testing.T) {
	for _, test := range []struct {
		operation abi.Operation
		input     string
	}{
		{operation: abi.UpdateZone, input: `{"Kind":"primary"}`},
		{operation: abi.DeleteZone},
		{operation: abi.RectifyZone},
		{operation: abi.NotifyZone},
		{operation: abi.AxfrZone},
		{operation: abi.SetDNSSEC, input: `true`},
		{operation: abi.PatchZoneSettings, input: `{"Set":{"soa_edit_api":{"String":"INCREASE"}}}`},
		{operation: abi.ReplaceRRset, input: `{"Name":"catalog.example.","Type":"A","TTL":300,"Records":[{"Content":"192.0.2.1"}]}`},
		{operation: abi.DeleteRRset},
	} {
		t.Run(string(test.operation), func(t *testing.T) {
			reads := 0
			exchange := func(_ context.Context, request abi.HTTPRequest) (Response, error) {
				if request.Method != http.MethodGet || request.Query.Get("rrsets") != "false" ||
					!slices.Equal(request.Parts, []string{"api", "v1", "servers", "fixture", "zones", "catalog.example."}) {
					t.Fatalf("unexpected request: %s %v", request.Method, request.Parts)
				}
				reads++
				return Response{StatusCode: http.StatusOK, Body: []byte(`{"id":"catalog.example.","name":"catalog.example.","kind":"Producer","dnssec":false}`)}, nil
			}
			_, err := Dispatch(t.Context(), abi.Request{
				Operation: test.operation, ZoneID: "catalog.example.",
				Settings: map[string]string{baseURLKey: "https://dns.example.test/", serverIDKey: "fixture"},
				Name:     "catalog.example.", Type: "A", Input: []byte(test.input),
			}, exchange)
			if reads != 1 || !errors.Is(err, connector.ErrUnsupported) {
				t.Fatalf("%s = %v after %d reads, want unsupported after one metadata read", test.operation, err, reads)
			}
		})
	}
}

func TestDispatchSeparatesReadOnlyFromUnavailableMutationCapabilities(t *testing.T) {
	for _, fixture := range []struct {
		name   string
		status int
		config string
		want   error
	}{
		{"read-only", http.StatusOK, `[{"name":"launch","value":"bind"}]`, connector.ErrUnsupported},
		{"unavailable", http.StatusServiceUnavailable, `{}`, connector.ErrUnavailable},
		{"forbidden", http.StatusForbidden, `{}`, connector.ErrUnavailable},
		{"transport", 0, "", connector.ErrUnavailable},
		{"malformed", http.StatusOK, `{}`, connector.ErrUnavailable},
		{"missing launch", http.StatusOK, `[]`, connector.ErrUnavailable},
		{"empty launch", http.StatusOK, `[{"name":"launch","value":" , "}]`, connector.ErrUnavailable},
		{"conflicting launch", http.StatusOK, `[{"name":"launch","value":"bind"},{"name":"launch","value":"gsqlite3"}]`, connector.ErrUnavailable},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			for _, operation := range []abi.Operation{abi.GetZoneMetadata, abi.DeleteZone, abi.ReplaceRRset, abi.DeleteRRset, abi.RectifyZone, abi.NotifyZone} {
				t.Run(string(operation), func(t *testing.T) {
					writes := 0
					exchange := func(_ context.Context, req abi.HTTPRequest) (Response, error) {
						path := req.Parts[4:]
						switch {
						case req.Method == http.MethodGet && slices.Equal(path, []string{"zones", "example.test."}) && req.Query.Get("rrsets") == "false":
							return Response{StatusCode: http.StatusOK, Body: []byte(`{"id":"example.test.","name":"example.test.","kind":"Primary","dnssec":true}`)}, nil
						case req.Method == http.MethodGet && slices.Equal(path, []string{"config"}):
							if fixture.status == 0 {
								return Response{}, &connector.Error{Kind: connector.ErrUnavailable, Code: "read_failed"}
							}
							return Response{StatusCode: fixture.status, Body: []byte(fixture.config)}, nil
						case req.Method == http.MethodPut && slices.Equal(path, []string{"zones", "example.test.", "notify"}):
							writes++
							return Response{StatusCode: http.StatusNoContent}, nil
						default:
							t.Fatalf("unexpected request: %s %v", req.Method, req.Parts)
							return Response{}, nil
						}
					}
					value, err := Dispatch(t.Context(), abi.Request{
						Operation: operation, ZoneID: "example.test.",
						Name: "example.test.", Type: "A", Input: []byte(`{"Name":"example.test.","Type":"A","TTL":300,"Records":[{"Content":"192.0.2.1"}]}`),
						Settings: map[string]string{baseURLKey: "https://dns.example.test/", serverIDKey: "fixture"},
					}, exchange)
					switch operation {
					case abi.GetZoneMetadata:
						metadata, ok := value.(connector.ZoneMetadata)
						if err != nil || !ok || metadata.ID != "example.test." || metadata.DNSSEC == nil || !*metadata.DNSSEC ||
							metadata.DeleteZone || metadata.MutationCapabilitiesUnavailable != errors.Is(fixture.want, connector.ErrUnavailable) ||
							!slices.Equal(metadata.Actions, []connector.ZoneAction{connector.ActionNotify}) {
							t.Fatalf("GetZoneMetadata() = %+v, %v", value, err)
						}
					case abi.NotifyZone:
						if err != nil || writes != 1 {
							t.Fatalf("NotifyZone() = %v after %d writes", err, writes)
						}
					default:
						if !errors.Is(err, fixture.want) || writes != 0 {
							t.Fatalf("%s = %v after %d writes, want %v", operation, err, writes, fixture.want)
						}
						if (operation == abi.ReplaceRRset || operation == abi.DeleteRRset) && errors.Is(err, connector.ErrUnavailable) {
							wantCode := "backend_config_unavailable"
							if fixture.status == 0 {
								wantCode = "read_failed"
							}
							var failure *connector.Error
							if !errors.As(err, &failure) || failure.StatusCode != fixture.status || failure.Code != wantCode {
								t.Fatalf("%s = %v (status %d), want %s (status %d)", operation, err, connector.ErrorStatusCode(err), wantCode, fixture.status)
							}
						}
					}
				})
			}
		})
	}
}

func TestGetZoneMetadataReturnsCanceledCapabilityRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	client := &Client{exchange: func(ctx context.Context, req abi.HTTPRequest) (Response, error) {
		if slices.Equal(req.Parts, []string{"config"}) {
			cancel()
			return Response{}, ctx.Err()
		}
		return Response{StatusCode: http.StatusOK, Body: []byte(`{"id":"example.test.","name":"example.test.","kind":"Native"}`)}, nil
	}}
	if _, err := client.GetZoneMetadata(ctx, "example.test."); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetZoneMetadata() = %v, want context cancellation", err)
	}
}

func TestInventoryChecksServerAndReadsKeysWithoutConfiguration(t *testing.T) {
	var provider Provider
	if !provider.Manifest().Inventory {
		t.Fatal("missing inventory operations")
	}
	settings := map[string]string{baseURLKey: "https://dns.example.test/", serverIDKey: "fixture"}
	const zone = "example.test."
	const metadata = `"id":"example.test.","name":"example.test.","kind":"Native","dnssec":true`
	var calls []string
	server := `{"daemon_type":"authoritative","version":"5.0.0"}`
	exchange := func(_ context.Context, req abi.HTTPRequest) (Response, error) {
		path := strings.Join(req.Parts[4:], "/")
		calls = append(calls, path)
		var body string
		switch path {
		case "":
			body = server
		case "zones":
			body = `[{` + metadata + `}]`
		case "zones/" + zone:
			body = `{` + metadata + `,"rrsets":[{"name":"example.test.","type":"A","ttl":300,"comments":[],"records":[{"content":"192.0.2.1","disabled":true}]}]}`
		case "zones/" + zone + "/cryptokeys":
			body = `[{"id":1,"keytype":"zsk","active":true,"published":true,"dnskey":"256 3 13 AQIDBA=="}]`
		default:
			t.Fatalf("unexpected request %q", path)
		}
		return Response{StatusCode: 200, Body: []byte(body)}, nil
	}
	request := abi.Request{Operation: abi.ListInventoryPage, Settings: settings, Input: []byte(`{"Limit":50}`)}
	result, err := Dispatch(t.Context(), request, exchange)
	page, ok := result.(connector.InventoryPage)
	if err != nil || !ok || page.RecordModel != connector.RecordModelRRsets || len(page.Items) != 1 || page.Items[0].ID != zone || !slices.Equal(calls, []string{"", "zones"}) {
		t.Fatalf("catalog = %+v, %v, calls %v", result, err, calls)
	}
	result, err = Dispatch(t.Context(), abi.Request{Operation: abi.GetZoneInventory, ZoneID: zone, Settings: settings}, exchange)
	observed, ok := result.(abi.ZoneInventory)
	if err != nil || !ok || len(calls) != 4 || len(observed.Zone.PublishedRRsets) != 1 || observed.Zone.PublishedRRsets[0].Type != "DNSKEY" ||
		len(observed.Zone.RRsets) != 1 || len(observed.Zone.RRsets[0].Records) != 1 ||
		observed.Zone.RRsets[0].Records[0].Disabled == nil || !*observed.Zone.RRsets[0].Records[0].Disabled {
		t.Fatalf("zone = %+v, %v, calls %v", result, err, calls)
	}
	server = `{"daemon_type":"authoritative","version":"4.0"}`
	calls = nil
	if _, err = Dispatch(t.Context(), request, exchange); !errors.Is(err, connector.ErrUnsupported) || len(calls) != 1 {
		t.Fatalf("unsupported server: %v, calls %v", err, calls)
	}
}
