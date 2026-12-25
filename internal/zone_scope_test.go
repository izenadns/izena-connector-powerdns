package internal

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestTransferFactsAcrossZoneReads(t *testing.T) {
	const wire = `{"id":"zone-17","name":"Dual.Example.","kind":"Slave","masters":["[2001:db8::1]:5353","192.0.2.1","192.0.2.1:53"],"rrsets":[]}`
	want := &connector.Transfer{
		Role: connector.RoleSecondary, View: "default", Class: "IN",
		Sources: []string{"192.0.2.1:53", "[2001:db8::1]:5353"},
	}
	for _, op := range []abi.Operation{abi.ListZonesPage, abi.ListInventoryPage, abi.GetZoneMetadata, abi.GetZone, abi.GetZoneInventory} {
		t.Run(string(op), func(t *testing.T) {
			reads := 0
			value, err := Dispatch(t.Context(), abi.Request{Operation: op, ZoneID: "zone-17", Input: []byte(`{"Limit":1}`)}, func(_ context.Context, req abi.HTTPRequest) (Response, error) {
				if req.Method != http.MethodGet {
					t.Fatalf("unexpected method %s", req.Method)
				}
				body := wire
				switch {
				case len(req.Parts) == 4:
					body = `{"daemon_type":"authoritative","version":"5.1.0"}`
				case req.Parts[4] == "config":
					body = `[{"name":"launch","value":"gpgsql"}]`
				default:
					reads++
					if len(req.Parts) == 5 {
						body = "[" + body + "]"
					}
				}
				return Response{StatusCode: http.StatusOK, Body: []byte(body)}, nil
			})
			if err != nil || reads != 1 {
				t.Fatalf("scope reads=%d error=%v", reads, err)
			}
			var got *connector.Transfer
			switch v := value.(type) {
			case connector.Page[connector.ZoneMetadata]:
				got = v.Items[0].Transfer
			case connector.InventoryPage:
				got = v.Items[0].Transfer
			case connector.ZoneMetadata:
				got = v.Transfer
			case abi.ZoneDetail:
				got = v.Transfer
			case abi.ZoneInventory:
				got = v.Zone.Transfer
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("transfer = %+v, want %+v", got, want)
			}
		})
	}
}

func TestZoneBackendFeatures(t *testing.T) {
	var configReads int
	config := `[{"name":"launch","value":"gpgsql"},{"name":"gpgsql-dnssec","value":"yes"},{"name":"other","value":"discard-me"}]`
	read := func(kind string, features []byte) abi.ZoneDetail {
		t.Helper()
		value, err := Dispatch(t.Context(), abi.Request{Operation: abi.GetZone, ZoneID: "zone-17", Input: features}, func(_ context.Context, req abi.HTTPRequest) (Response, error) {
			body := `{"id":"zone-17","name":"Dual.Example.","kind":"` + kind + `","rrsets":[]}`
			if req.Parts[4] == "config" {
				configReads++
				body = config
			}
			return Response{StatusCode: http.StatusOK, Body: []byte(body)}, nil
		})
		detail, ok := value.(abi.ZoneDetail)
		if err != nil || !ok {
			t.Fatalf("zone detail %T, error %v", value, err)
		}
		return detail
	}
	first := read("Native", nil)
	if !first.Capabilities.WriteRRsets || len(first.BackendFeatures) == 0 || strings.Contains(string(first.BackendFeatures), "discard-me") {
		t.Fatal("expected only normalized backend features")
	}
	secondary := read("Slave", first.BackendFeatures)
	if secondary.Capabilities.WriteRRsets || !secondary.Capabilities.DeleteZone || configReads != 1 || len(secondary.BackendFeatures) != 0 {
		t.Fatal("expected fresh zone role without re-reading or renewing server features")
	}
	config = `[{"name":"launch","value":"bind"}]`
	if read("Native", nil).Capabilities.WriteRRsets || configReads != 2 {
		t.Fatal("live zone read missed a backend change")
	}
}

func TestUnsupportedScopeDoesNotLoseRole(t *testing.T) {
	for _, unknown := range []string{"", "upstream.invalid", "192.0.2.2:0", "[fe80::1%net]:53", "192.0.2.2:65536", "[::ffff:0.0.0.0]:53"} {
		sources := []string{"192.0.2.1", unknown}
		tr, apex := zoneScope("secondary", zoneMetadataWire{Name: "test.", TransferPrimaries: &sources})
		if tr == nil || tr.Role != connector.RoleSecondary || len(tr.Sources) != 0 || apex != "" {
			t.Fatalf("unknown source %q gave %+v, %q", unknown, tr, apex)
		}
	}
	for _, wire := range []zoneMetadataWire{{Name: "test..blue"}, {Name: "test.", Variant: "blue"}, {Name: "test.", View: "east"}, {Name: "unknown name."}} {
		tr, apex := zoneScope("primary", wire)
		if tr == nil || tr.View != "" || apex != "" {
			t.Fatalf("unsafe scope %+v, %q", tr, apex)
		}
	}
	tr, apex := zoneScope("primary", zoneMetadataWire{Name: "."})
	if tr == nil || tr.Class != "IN" || tr.View != "default" || apex != "" {
		t.Fatalf("root scope %+v, %q", tr, apex)
	}
	if tr, apex := zoneScope("native", zoneMetadataWire{Name: "MiXed.Test."}); tr != nil || apex != "mixed.test." {
		t.Fatal("native zone conflated with a transfer")
	}
}

func TestLastLiveRoleCheckRefusesStaleEditor(t *testing.T) {
	kind := "Master"
	writes := 0
	c := &Client{exchange: func(_ context.Context, req abi.HTTPRequest) (Response, error) {
		if req.Method != http.MethodGet {
			writes++
			return Response{StatusCode: http.StatusNoContent}, nil
		}
		if req.Parts[0] == "config" {
			return Response{StatusCode: http.StatusOK, Body: []byte(`[{"name":"launch","value":"gpgsql"}]`)}, nil
		}
		return Response{StatusCode: http.StatusOK, Body: []byte(`{"id":"opaque","name":"example.org.","kind":"` + kind + `","rrsets":[]}`)}, nil
	}}
	current, err := c.GetZone(t.Context(), "opaque")
	if err != nil || !current.Capabilities.WriteRRsets {
		t.Fatal("expected a writable primary")
	}
	kind = "Slave"
	for _, recordType := range []string{"SOA", "A"} {
		if err := c.ReplaceRRset(t.Context(), current.ID, connector.RRsetReplaceInput{Name: current.Name, Type: recordType}); !errors.Is(err, connector.ErrUnsupported) {
			t.Fatalf("replace: %v", err)
		}
		if err := c.DeleteRRset(t.Context(), current.ID, current.Name, recordType); !errors.Is(err, connector.ErrUnsupported) {
			t.Fatalf("delete: %v", err)
		}
	}
	if writes != 0 {
		t.Fatal("attempted to write to a secondary")
	}
	kind = "Native"
	if err := c.DeleteRRset(t.Context(), current.ID, current.Name, "A"); err != nil || writes != 1 {
		t.Fatalf("writable role change = %v, %d writes", err, writes)
	}
}

func TestCacheInvalidationUsesValidatedApex(t *testing.T) {
	const zone = `{"id":"opaque-id","name":"DuAl.example.","kind":"Master","rrsets":[{"name":"a.dual.example.","type":"A","ttl":300,"records":[],"comments":[]}]}`
	manifest := (&Provider{}).Manifest()
	if !manifest.Description.SharedStorage || !manifest.Description.Transfers || !manifest.ZoneCache {
		t.Fatal("missing opt-in")
	}
	flushes := 0
	exchange := func(_ context.Context, req abi.HTTPRequest) (Response, error) {
		if req.Method == http.MethodGet {
			return Response{StatusCode: 200, Body: []byte(zone)}, nil
		}
		if req.Method != http.MethodPut || !slices.Equal(req.Parts, []string{"api", "v1", "servers", "localhost", "cache", "flush"}) ||
			req.Query.Encode() != "domain=dual.example." || len(req.Body) != 0 || !req.Action {
			t.Fatal("wrong cache scope")
		}
		flushes++
		return Response{StatusCode: 200}, nil
	}
	read, err := Dispatch(t.Context(), abi.Request{Operation: abi.GetRRset, ZoneID: "opaque-id", Name: "a.dual.example.", Type: "A"}, exchange)
	rrset, ok := read.(connector.RRset)
	if err != nil || !ok || rrset.ZoneName != "dual.example." {
		t.Fatalf("RRset scope: %+v, %v", read, err)
	}
	req := abi.Request{Operation: abi.InvalidateZoneCache, Name: rrset.ZoneName}
	if _, err := Dispatch(t.Context(), req, exchange); err != nil || flushes != 1 {
		t.Fatalf("flush: %v, calls=%d", err, flushes)
	}
	if allowedRequest(req, abi.HTTPRequest{Method: http.MethodPut, Parts: []string{"cache", "flush"}, Query: url.Values{"domain": {"dual.example.", "unrelated.example."}}, Action: true}) {
		t.Fatal("accepted additional scope")
	}
	for _, bad := range []string{"", ".", "relative", "Tld.", "test..other.", "*.example.", "name$.", "other.example.&", strings.Repeat("x", 64) + ".", strings.Repeat("y.", 128)} {
		if _, err := Dispatch(t.Context(), abi.Request{Operation: abi.InvalidateZoneCache, Name: bad}, exchange); !errors.Is(err, connector.ErrValidation) {
			t.Fatalf("invalid scope %q: %v", bad, err)
		}
	}
	if flushes != 1 {
		t.Fatal("sent invalid cache scope")
	}
}

func TestExactCacheScopeIncludesSOAButSkipsManagedAndTransferredRecords(t *testing.T) {
	for _, tc := range []struct{ kind, rrType, apex string }{
		{"Master", "SOA", "example.test."},
		{"Native", "NS", "example.test."},
		{"Native", "DNSKEY", ""},
		{"Slave", "A", ""},
	} {
		client := &Client{exchange: func(context.Context, abi.HTTPRequest) (Response, error) {
			body := `{"id":"opaque","name":"example.test.","kind":"` + tc.kind + `","rrsets":[{"name":"example.test.","type":"` + tc.rrType + `","ttl":300,"records":[],"comments":[]}]}`
			return Response{StatusCode: http.StatusOK, Body: []byte(body)}, nil
		}}
		set, err := client.GetRRset(t.Context(), "opaque", "example.test.", tc.rrType)
		if err != nil || set.ZoneName != tc.apex {
			t.Fatalf("%s %s apex = %q, err = %v", tc.kind, tc.rrType, set.ZoneName, err)
		}
	}
}
