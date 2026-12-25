//go:build integration

package internal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

func TestPowerDNSSharedCacheAndReadAfterWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	type member struct {
		*Client
		resolver *net.Resolver
	}
	connect := func(name string) member {
		t.Helper()
		address := os.Getenv("IZENA_PDNS_MEMBER_" + name + "_DNS")
		if address == "" {
			t.Fatal("missing shared PowerDNS listener")
		}
		client, err := NewClient(Config{BaseURL: os.Getenv("IZENA_PDNS_MEMBER_" + name + "_URL"), APIKey: os.Getenv("IZENA_PDNS_API_KEY")})
		if err != nil {
			t.Fatal(err)
		}
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, address)
		}}
		return member{client, resolver}
	}
	a, b := connect("A"), connect("B")
	create := func(prefix string) connector.Zone {
		t.Helper()
		name := fmt.Sprintf("%s-%d.example.", prefix, time.Now().UnixNano())
		zone, err := a.CreateZone(ctx, connector.ZoneCreateInput{Name: name, Kind: "native", Settings: map[string][]string{"nameservers": {"ns." + name}}})
		if err != nil || zone.CacheApex != name {
			t.Fatalf("creation scope = %q, error = %v", zone.CacheApex, err)
		}
		t.Cleanup(func() { _ = a.DeleteZone(context.WithoutCancel(ctx), zone.ID) })
		return zone
	}
	zone, control := create("cache"), create("control")
	sibling, missing := "www."+zone.Name, "missing."+zone.Name
	const oldIP, newIP = "192.0.2.1", "192.0.2.2"
	replace := func(writer member, id, name, ip string) {
		t.Helper()
		err := writer.ReplaceRRset(ctx, id, connector.RRsetReplaceInput{Name: name, Type: "A", TTL: 300, Records: []connector.Record{{Content: ip}}})
		if err != nil {
			t.Fatalf("replace %s: %v", name, err)
		}
	}
	expect := func(reader member, name, ip string) {
		t.Helper()
		values, err := reader.resolver.LookupNetIP(ctx, "ip4", name)
		if ip == "" {
			var dnsErr *net.DNSError
			if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
				t.Fatalf("wanted negative answer for %s: %v, %v", name, values, err)
			}
			return
		}
		if err != nil || len(values) != 1 || values[0].String() != ip {
			t.Fatalf("DNS %s: %v, %v, want %s", name, values, err, ip)
		}
	}
	flush := func(apex string) {
		t.Helper()
		for _, node := range []member{a, b} {
			if err := node.InvalidateZoneCache(ctx, apex); err != nil {
				t.Fatalf("cache invalidation: %v", err)
			}
		}
	}
	replace(a, zone.ID, zone.Name, oldIP)
	replace(a, zone.ID, sibling, oldIP)
	replace(a, control.ID, control.Name, oldIP)
	expect(b, zone.Name, oldIP)
	expect(b, sibling, oldIP)
	expect(b, missing, "")
	expect(b, control.Name, oldIP)
	for _, name := range []string{zone.Name, sibling, missing} {
		replace(a, zone.ID, name, newIP)
	}
	replace(a, control.ID, control.Name, newIP)
	peer, err := b.GetRRset(ctx, zone.ID, sibling, "A")
	if err != nil || peer.ZoneName != zone.Name || len(peer.Records) != 1 || peer.Records[0].Content != newIP {
		t.Fatalf("peer management did not see write: %v", err)
	}
	expect(b, zone.Name, oldIP)
	expect(b, sibling, oldIP)
	expect(b, missing, "")
	flush(peer.ZoneName)
	for _, name := range []string{zone.Name, sibling, missing} {
		expect(b, name, newIP)
	}
	expect(b, control.Name, oldIP)
	expect(a, sibling, newIP)
	// Lose a successful response on the second writer. The change can
	// become visible through the API without refreshing the first listener.
	lost := *b.Client
	writes := 0
	lost.exchange = func(ctx context.Context, request abi.HTTPRequest) (Response, error) {
		response, err := b.ExchangeHTTP(ctx, request)
		if request.Method == http.MethodPatch {
			writes++
			if err == nil && response.StatusCode/100 == 2 {
				return Response{}, connector.ErrTimeout
			}
		}
		return response, err
	}
	err = lost.ReplaceRRset(ctx, zone.ID, connector.RRsetReplaceInput{
		Name: sibling, Type: "A", TTL: 300, Records: []connector.Record{{Content: oldIP}},
	})
	if !errors.Is(err, connector.ErrTimeout) || writes != 1 {
		t.Fatalf("lost response sent %d writes, error = %v", writes, err)
	}
	stored, err := a.GetRRset(ctx, zone.ID, sibling, "A")
	if err != nil || len(stored.Records) != 1 || stored.Records[0].Content != oldIP {
		t.Fatalf("first member did not see the second write: %v", err)
	}
	expect(a, sibling, newIP)
	flush(peer.ZoneName)
	expect(a, sibling, oldIP)
	beforeDelete, err := a.GetZoneMetadata(ctx, zone.ID)
	if err != nil || beforeDelete.CacheApex != zone.Name {
		t.Fatalf("deletion scope: %v", err)
	}
	if err := a.DeleteZone(ctx, zone.ID); err != nil {
		t.Fatal(err)
	}
	flush(beforeDelete.CacheApex)
	if _, err := b.GetZoneMetadata(ctx, zone.ID); !errors.Is(err, connector.ErrNotFound) {
		t.Fatalf("peer retained deleted zone: %v", err)
	}
	if values, err := b.resolver.LookupNetIP(ctx, "ip4", zone.Name); err == nil || len(values) != 0 {
		t.Fatal("peer still served the deleted zone")
	}
	expect(b, control.Name, oldIP)
}
