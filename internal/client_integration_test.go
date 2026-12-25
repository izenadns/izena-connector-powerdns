//go:build integration

package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/izenadns/izena-connector-interface/connector"
)

func TestPowerDNSFixtureDNSSECAndRectify(t *testing.T) {
	baseURL := os.Getenv("IZENA_PDNS_URL")
	apiKey := os.Getenv("IZENA_PDNS_API_KEY")
	if baseURL == "" || apiKey == "" {
		t.Fatal("IZENA_PDNS_URL and IZENA_PDNS_API_KEY are required for the PowerDNS fixture")
	}
	client, err := NewClient(Config{BaseURL: baseURL, ServerID: "localhost", APIKey: apiKey, ActionTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	if _, err := client.Probe(t.Context()); err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	zoneID := fmt.Sprintf("pr018-%d.example.", time.Now().UnixNano())
	if _, err := client.CreateZone(context.Background(), connector.ZoneCreateInput{Name: zoneID, Kind: "native", Settings: map[string][]string{"nameservers": {"ns1." + zoneID}}}); err != nil {
		t.Fatalf("CreateZone() error = %v", err)
	}
	t.Cleanup(func() { _ = client.DeleteZone(context.Background(), zoneID) })
	zone, err := client.GetZone(t.Context(), zoneID)
	if err != nil || zone.Capabilities == nil || !zone.Capabilities.WriteRRsets || !zone.Capabilities.EditSOA || !zone.Capabilities.RecordComments || len(zone.Capabilities.RecordOptions) != 1 {
		t.Fatalf("SQLite zone capabilities = %+v, %v", zone.Capabilities, err)
	}
	for _, test := range []struct {
		requestedType string
		returnedType  string
		content       string
	}{
		{requestedType: "TYPE1", returnedType: "A", content: "192.0.2.1"},
		{requestedType: "TYPE65280", returnedType: "TYPE65280", content: `\# 4 01020304`},
	} {
		t.Run(test.requestedType, func(t *testing.T) {
			name := "numeric." + zoneID
			if err := client.ReplaceRRset(t.Context(), zoneID, connector.RRsetReplaceInput{
				Name: name, Type: test.requestedType, TTL: 300, Records: []connector.Record{{Content: test.content}},
			}); err != nil {
				t.Fatalf("ReplaceRRset() error = %v", err)
			}
			rrset, err := client.GetRRset(t.Context(), zoneID, name, test.requestedType)
			if err != nil {
				t.Fatalf("GetRRset() error = %v", err)
			}
			if rrset.Name != name || rrset.Type != test.returnedType || rrset.TTL != 300 || len(rrset.Records) != 1 || rrset.Records[0].Content != test.content {
				t.Fatalf("rrset = %+v", rrset)
			}
		})
	}
	checkInventory := func(signed bool) {
		t.Helper()
		page, err := client.ListZonesPage(t.Context(), connector.PageInput{Limit: 100})
		if err != nil || !slices.ContainsFunc(page.Items, func(z connector.ZoneMetadata) bool {
			return z.ID == zoneID && z.DNSSEC != nil && *z.DNSSEC == signed
		}) {
			t.Fatalf("expected inventory DNSSEC=%t: %v", signed, err)
		}
	}
	checkInventory(false)
	status, err := client.GetDNSSEC(context.Background(), zoneID)
	if err != nil || status.Enabled {
		t.Fatalf("initial DNSSEC status = %+v, error = %v", status, err)
	}
	if err := client.SetDNSSEC(context.Background(), zoneID, true); err != nil {
		t.Fatalf("SetDNSSEC(true) error = %v", err)
	}
	status, err = client.GetDNSSEC(context.Background(), zoneID)
	if err != nil || !status.Enabled || status.Active == nil || !*status.Active {
		t.Fatalf("secured DNSSEC status = %+v, error = %v", status, err)
	}
	if len(status.Keys) == 0 {
		t.Fatalf("secured DNSSEC keys = %+v, want PowerDNS public key metadata", status.Keys)
	}
	checkInventory(true)
	signed, err := client.GetZone(t.Context(), zoneID)
	if err != nil || !slices.ContainsFunc(signed.PublishedRRsets, func(set connector.PublishedRRset) bool {
		return set.Name == zoneID && set.Type == "DNSKEY" && len(set.Records) > 0
	}) {
		t.Fatal("signed zone did not expose its public DNSKEY")
	}
	if err := client.RectifyZone(context.Background(), zoneID); err != nil {
		t.Fatalf("RectifyZone() error = %v", err)
	}
	if err := client.SetDNSSEC(context.Background(), zoneID, false); err != nil {
		t.Fatalf("SetDNSSEC(false) error = %v", err)
	}
	status, err = client.GetDNSSEC(context.Background(), zoneID)
	if err != nil || status.Enabled {
		t.Fatalf("unsecured DNSSEC status = %+v, error = %v", status, err)
	}
}

func TestPowerDNSFixtureZoneAndRRsetLifecycle(t *testing.T) {
	client, err := NewClient(Config{BaseURL: os.Getenv("IZENA_PDNS_URL"), APIKey: os.Getenv("IZENA_PDNS_API_KEY")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	name := fmt.Sprintf("replace-%d.example.", time.Now().UnixNano())
	input := connector.ZoneCreateInput{Name: name, Kind: "native", Settings: map[string][]string{"nameservers": {"ns1." + name}}}
	zone, err := client.CreateZone(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup := context.WithoutCancel(ctx)
		if err := client.DeleteZone(cleanup, zone.ID); err != nil {
			t.Errorf("DeleteZone: %v", err)
		} else if _, err := client.GetZone(cleanup, zone.ID); !errors.Is(err, connector.ErrNotFound) {
			t.Errorf("deleted zone: %v", err)
		}
	})
	if _, err := client.CreateZone(ctx, input); !errors.Is(err, connector.ErrConflict) {
		t.Fatalf("duplicate zone: %v", err)
	}
	for _, kind := range []string{"native", "primary"} {
		if kind == "primary" {
			result, err := client.UpdateZone(ctx, zone.ID, connector.ZoneUpdateInput{Kind: kind})
			if err != nil || !result.Attempted {
				t.Fatalf("conversion to primary: %+v, %v", result, err)
			}
		}
		result, err := client.UpdateZone(ctx, zone.ID, connector.ZoneUpdateInput{Kind: "secondary"})
		if !errors.Is(err, connector.ErrUnsupported) || result.Attempted {
			t.Fatalf("conversion from %s without transfer primaries: %+v, %v", kind, result, err)
		}
		saved, err := client.GetZone(ctx, zone.ID)
		if err != nil || saved.Kind != kind {
			t.Fatalf("saved kind = %q, want %q: %v", saved.Kind, kind, err)
		}
	}
	set := connector.RRsetReplaceInput{Name: "www." + name, Type: "A", TTL: 300, Records: []connector.Record{{Content: "192.0.2.1"}, {Content: "192.0.2.2"}}}
	neighbor := connector.RRsetReplaceInput{Name: "txt." + name, Type: "TXT", TTL: 300, Records: []connector.Record{{Content: `"neighbor"`}}}
	for _, rr := range []connector.RRsetReplaceInput{set, neighbor} {
		if err := client.ReplaceRRset(ctx, zone.ID, rr); err != nil {
			t.Fatal(err)
		}
	}
	set.TTL, set.Records = 120, set.Records[1:]
	if err := client.ReplaceRRset(ctx, zone.ID, set); err != nil {
		t.Fatal(err)
	}
	current, err := client.GetRRset(ctx, zone.ID, set.Name, set.Type)
	if err != nil || current.TTL != 120 || len(current.Records) != 1 || current.Records[0].Content != "192.0.2.2" {
		t.Fatalf("replacement = %+v, %v", current, err)
	}
	for range 2 {
		if err := client.DeleteRRset(ctx, zone.ID, set.Name, set.Type); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.GetRRset(ctx, zone.ID, set.Name, set.Type); !errors.Is(err, connector.ErrNotFound) {
		t.Fatalf("deleted RRset: %v", err)
	}
	remaining, err := client.GetRRset(ctx, zone.ID, neighbor.Name, neighbor.Type)
	if err != nil || len(remaining.Records) != 1 || remaining.Records[0].Content != neighbor.Records[0].Content {
		t.Fatalf("neighbor = %+v, %v", remaining, err)
	}
}

func TestPowerDNSFixtureNotifyAndAXFR(t *testing.T) {
	primaryURL := os.Getenv("IZENA_PDNS_PRIMARY_URL")
	secondaryURL := os.Getenv("IZENA_PDNS_SECONDARY_URL")
	apiKey := os.Getenv("IZENA_PDNS_API_KEY")
	if primaryURL == "" || secondaryURL == "" || apiKey == "" {
		t.Fatal("IZENA_PDNS_PRIMARY_URL, IZENA_PDNS_SECONDARY_URL and IZENA_PDNS_API_KEY are required for action fixtures")
	}
	primary, err := NewClient(Config{BaseURL: primaryURL, ServerID: "localhost", APIKey: apiKey, ActionTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("primary NewClient() error = %v", err)
	}
	secondary, err := NewClient(Config{BaseURL: secondaryURL, ServerID: "localhost", APIKey: apiKey, ActionTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("secondary NewClient() error = %v", err)
	}
	zoneID := fmt.Sprintf("pr018-actions-%d.example.", time.Now().UnixNano())
	if _, err := primary.CreateZone(t.Context(), connector.ZoneCreateInput{Name: zoneID, Kind: "primary", Settings: map[string][]string{"nameservers": {"ns1." + zoneID}}}); err != nil {
		t.Fatalf("primary CreateZone() error = %v", err)
	}
	t.Cleanup(func() { _ = primary.DeleteZone(context.WithoutCancel(t.Context()), zoneID) })
	if err := primary.NotifyZone(t.Context(), zoneID); err != nil {
		t.Fatalf("NotifyZone() error = %v", err)
	}
	primaryIP := os.Getenv("IZENA_PDNS_PRIMARY_IP")
	if primaryIP == "" {
		primaryIP = "10.253.57.10"
	}
	if _, err := secondary.CreateZone(t.Context(), connector.ZoneCreateInput{Name: zoneID, Kind: "secondary", Settings: map[string][]string{"transfer_primaries": {primaryIP + ":5353"}}}); err != nil {
		t.Fatalf("secondary CreateZone() error = %v", err)
	}
	t.Cleanup(func() { _ = secondary.DeleteZone(context.WithoutCancel(t.Context()), zoneID) })
	for _, endpoint := range []struct {
		client  *Client
		role    string
		sources []string
	}{
		{primary, connector.RolePrimary, nil},
		{secondary, connector.RoleSecondary, []string{primaryIP + ":5353"}},
	} {
		page, err := endpoint.client.ListZonesPage(t.Context(), connector.PageInput{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		idx := slices.IndexFunc(page.Items, func(item connector.ZoneMetadata) bool { return item.ID == zoneID })
		if idx < 0 {
			t.Fatal("missing transfer zone in catalog")
		}
		listed := page.Items[idx].Transfer
		current, err := endpoint.client.GetZone(t.Context(), zoneID)
		if err != nil || listed == nil || listed.Role != endpoint.role || !slices.Equal(listed.Sources, endpoint.sources) ||
			current.Transfer == nil || current.Transfer.Role != listed.Role || !slices.Equal(current.Transfer.Sources, listed.Sources) {
			t.Fatalf("transfer facts: listed=%+v current=%+v error=%v", listed, current.Transfer, err)
		}
		if endpoint.role == connector.RoleSecondary && (current.Capabilities.WriteRRsets || current.Capabilities.EditSOA) {
			t.Fatal("secondary advertised edits")
		}
	}
	if err := secondary.ReplaceRRset(t.Context(), zoneID, connector.RRsetReplaceInput{Name: zoneID, Type: "SOA"}); !errors.Is(err, connector.ErrUnsupported) {
		t.Fatalf("secondary replacement = %v", err)
	}
	if err := secondary.DeleteRRset(t.Context(), zoneID, zoneID, "NS"); !errors.Is(err, connector.ErrUnsupported) {
		t.Fatalf("secondary deletion = %v", err)
	}
	if err := primary.InvalidateZoneCache(t.Context(), zoneID); err != nil {
		t.Fatalf("primary cache invalidation = %v", err)
	}
	updated, err := secondary.UpdateZone(t.Context(), zoneID, connector.ZoneUpdateInput{Kind: "secondary"})
	if err != nil || updated.Attempted {
		t.Fatalf("reapplying secondary kind attempted a write or failed: %+v, %v", updated, err)
	}
	upstream, err := secondary.Do(t.Context(), http.MethodGet, []string{"zones", zoneID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var saved zoneCreateWire
	if err := json.Unmarshal(upstream.Body, &saved); err != nil || saved.Kind != "Slave" || !slices.Equal(saved.Masters, []string{primaryIP + ":5353"}) {
		t.Fatal("secondary kind update lost the transfer primary")
	}
	// The secondary could have transferred the original zone during creation.
	name := "www." + zoneID
	if err := primary.ReplaceRRset(t.Context(), zoneID, connector.RRsetReplaceInput{
		Name: name, Type: "A", TTL: 300, Records: []connector.Record{{Content: "192.0.2.42"}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := secondary.AxfrZone(ctx, zoneID); err != nil {
		t.Fatalf("AxfrZone() error = %v", err)
	}
	for {
		current, err := secondary.GetZone(ctx, zoneID)
		if err != nil {
			t.Fatal(err)
		}
		for _, rrset := range current.RRsets {
			if rrset.Name == name && rrset.Type == "A" && len(rrset.Records) == 1 && rrset.Records[0].Content == "192.0.2.42" {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("the secondary did not receive the new RRset after AXFR")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestPowerDNSFixtureSOASerialPolicies(t *testing.T) {
	baseURL, apiKey := os.Getenv("IZENA_PDNS_URL"), os.Getenv("IZENA_PDNS_API_KEY")
	if baseURL == "" || apiKey == "" {
		t.Fatal("IZENA_PDNS_URL and IZENA_PDNS_API_KEY are required for the PowerDNS fixture")
	}
	client, err := NewClient(Config{BaseURL: baseURL, APIKey: apiKey})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	zoneID := fmt.Sprintf("soa-policy-%d.example.", time.Now().UnixNano())
	increase, serve, defaultPolicy := "INCREASE", "NONE", "DEFAULT"
	if _, err := client.CreateZone(ctx, connector.ZoneCreateInput{
		Name: zoneID,
		Kind: "native",
		Settings: map[string][]string{
			soaEditAPIKey: {increase},
			soaEditKey:    {serve},
			zoneDNSSECKey: {"true"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.DeleteZone(context.WithoutCancel(ctx), zoneID) })
	checkPolicy := func(key, want string) {
		t.Helper()
		settings, err := client.GetZoneSettings(ctx, zoneID)
		if err != nil {
			t.Fatal(err)
		}
		value, present := settings.Values[key]
		if want == "" && present || want != "" && (!present || value.String == nil || *value.String != want) {
			t.Fatalf("unexpected value for %s, want %q", key, want)
		}
	}
	checkPolicy(soaEditAPIKey, increase)
	checkPolicy(soaEditKey, serve)
	status, err := client.GetDNSSEC(ctx, zoneID)
	if err != nil || !status.Enabled {
		t.Fatalf("DNSSEC after creation = %+v, %v", status, err)
	}
	before, err := client.GetZoneMetadata(ctx, zoneID)
	if err != nil || before.Serial == nil {
		t.Fatalf("initial metadata = %+v, %v", before, err)
	}
	if err := client.ReplaceRRset(ctx, zoneID, connector.RRsetReplaceInput{
		Name: "before-reset." + zoneID, Type: "A", TTL: 300, Records: []connector.Record{{Content: "192.0.2.1"}},
	}); err != nil {
		t.Fatal(err)
	}
	increased, err := client.GetZoneMetadata(ctx, zoneID)
	if err != nil || increased.Serial == nil || *increased.Serial != *before.Serial+1 {
		t.Fatalf("INCREASE produced metadata %+v, %v", increased, err)
	}
	if err := client.PatchZoneSettings(ctx, zoneID, connector.ZoneSettingsPatch{
		Set: map[string]connector.SettingValue{soaEditAPIKey: {String: &defaultPolicy}},
	}); err != nil {
		t.Fatal(err)
	}
	checkPolicy(soaEditAPIKey, defaultPolicy)
	checkPolicy(soaEditKey, serve)
	if err := client.PatchZoneSettings(ctx, zoneID, connector.ZoneSettingsPatch{Reset: []string{soaEditAPIKey}}); err != nil {
		t.Fatal(err)
	}
	checkPolicy(soaEditAPIKey, "")
	checkPolicy(soaEditKey, serve)
	if err := client.ReplaceRRset(ctx, zoneID, connector.RRsetReplaceInput{
		Name: "after-reset." + zoneID, Type: "A", TTL: 300, Records: []connector.Record{{Content: "192.0.2.2"}},
	}); err != nil {
		t.Fatal(err)
	}
	after, err := client.GetZoneMetadata(ctx, zoneID)
	if err != nil || after.Serial == nil || *after.Serial != *increased.Serial {
		t.Fatalf("reset policy produced metadata %+v, %v", after, err)
	}
	if err := client.PatchZoneSettings(ctx, zoneID, connector.ZoneSettingsPatch{Reset: []string{soaEditKey}}); err != nil {
		t.Fatal(err)
	}
	checkPolicy(soaEditKey, "")
}

func TestPowerDNSFixtureReadOnlyCapabilities(t *testing.T) {
	baseURL, apiKey := os.Getenv("IZENA_PDNS_BIND_URL"), os.Getenv("IZENA_PDNS_API_KEY")
	if baseURL == "" || apiKey == "" {
		t.Fatal("IZENA_PDNS_BIND_URL and IZENA_PDNS_API_KEY are required for the BIND fixture")
	}
	client, err := NewClient(Config{BaseURL: baseURL, APIKey: apiKey})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := client.Capabilities(t.Context())
	if err != nil || len(catalog.ZoneKinds) != 0 {
		t.Fatalf("BIND catalog = %+v, %v", catalog, err)
	}
	zone, err := client.GetZone(t.Context(), "read-only.example.")
	if err != nil || len(zone.RRsets) == 0 || zone.Capabilities == nil {
		t.Fatalf("BIND zone = %+v, %v", zone, err)
	}
	caps := zone.Capabilities
	if caps.WriteRRsets || caps.EditSOA || caps.DeleteZone || caps.RecordComments || len(caps.RecordOptions) != 0 || len(caps.UpdateZoneKinds) != 0 {
		t.Fatalf("BIND zone advertised writes: %+v", caps)
	}
	metadata, err := client.GetZoneMetadata(t.Context(), zone.ID)
	if err != nil || metadata.DeleteZone || slices.Contains(metadata.Actions, connector.ActionRectify) {
		t.Fatalf("BIND zone metadata = %+v, %v", metadata, err)
	}
	patch := connector.ZoneSettingsPatch{Set: map[string]connector.SettingValue{soaEditAPIKey: {String: new("INCREASE")}}}
	if err := client.PatchZoneSettings(t.Context(), zone.ID, patch); !errors.Is(err, connector.ErrUnsupported) {
		t.Fatalf("BIND setting patch = %v, want unsupported", err)
	}
}

func TestPowerDNSFixtureMixedZoneInventory(t *testing.T) {
	baseURL, apiKey := os.Getenv("IZENA_PDNS_SECONDARY_URL"), os.Getenv("IZENA_PDNS_API_KEY")
	if baseURL == "" || apiKey == "" {
		t.Fatal("IZENA_PDNS_SECONDARY_URL and IZENA_PDNS_API_KEY are required for the catalog fixture")
	}
	client, err := NewClient(Config{BaseURL: baseURL, APIKey: apiKey})
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("catalog-mix-%d.example.", time.Now().UnixNano())
	primaryIP := os.Getenv("IZENA_PDNS_PRIMARY_IP")
	if primaryIP == "" {
		primaryIP = "10.253.57.10"
	}
	zones := []struct{ id, wireKind, kind string }{
		{"catalog-producer." + base, "Producer", "producer"},
		{"ordinary." + base, "Native", "native"},
		{"catalog-consumer." + base, "Consumer", "consumer"},
	}
	for _, zone := range zones {
		input := zoneCreateWire{Name: zone.id, Kind: zone.wireKind}
		if zone.kind == "consumer" {
			input.Masters = []string{primaryIP + ":5353"}
		} else {
			input.Nameservers = []string{"ns1." + base}
		}
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Do(t.Context(), http.MethodPost, []string{"zones"}, body); err != nil {
			t.Fatalf("create upstream %s fixture: %v", zone.kind, err)
		}
		t.Cleanup(func() {
			if _, err := client.Do(context.WithoutCancel(t.Context()), http.MethodDelete, []string{"zones", zone.id}, nil); err != nil {
				t.Errorf("delete upstream %s fixture: %v", zone.kind, err)
			}
		})
	}
	page, err := client.ListZonesPage(t.Context(), connector.PageInput{Limit: 1})
	if err != nil || page.NextCursor != "" {
		t.Fatalf("mixed zone inventory = %+v, %v", page, err)
	}
	for _, expected := range zones {
		if !slices.ContainsFunc(page.Items, func(item connector.ZoneMetadata) bool { return item.ID == expected.id && item.Kind == expected.kind }) {
			t.Fatalf("mixed inventory missed %s", expected.kind)
		}
		zone, err := client.GetZone(t.Context(), expected.id)
		if err != nil || zone.Kind != expected.kind || zone.Capabilities == nil {
			t.Fatalf("%s zone detail = %+v, %v", expected.kind, zone, err)
		}
		if expected.kind != "native" && (zone.Capabilities.DeleteZone || zone.Capabilities.WriteRRsets || zone.Capabilities.EditSOA || len(zone.Capabilities.Actions) != 0) {
			t.Fatalf("%s advertised unsupported writes: %+v", expected.kind, zone.Capabilities)
		}
		if expected.kind == "producer" && !zone.Capabilities.ViewSOA || expected.kind == "consumer" && zone.Capabilities.ViewSOA {
			t.Fatalf("%s SOA capability differs from provisioned apex: %+v", expected.kind, zone.Capabilities)
		}
	}
}
