package internal

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/izenadns/izena-connector-interface/connector"
)

// PowerDNS variants use a double dot before the variant name. Only an
// unambiguous default namespace can identify a transfer or cache subtree.
func zoneScope(kind string, wire zoneMetadataWire) (*connector.Transfer, string) {
	var transfer *connector.Transfer
	switch kind {
	case "primary", "secondary":
		transfer = &connector.Transfer{Role: kind}
		if kind == "secondary" && wire.TransferPrimaries != nil {
			transfer.Sources = sourceAddresses(*wire.TransferPrimaries)
		}
	case "native":
		// Native replication is separate from direct transfers.
	default:
		return nil, ""
	}
	if wire.View != "" || wire.Variant != "" || !validAbsoluteName(wire.Name) {
		return transfer, ""
	}
	if transfer != nil {
		transfer.Class, transfer.View = "IN", "default"
	}
	if kind == "secondary" || wire.Name == "." {
		return transfer, ""
	}
	return transfer, strings.ToLower(wire.Name)
}

// A bare PowerDNS primary address uses DNS port 53. One unrecognized
// reference invalidates all matching evidence for the receiver.
func sourceAddresses(values []string) []string {
	var sources []string
	for _, value := range values {
		endpoint, err := netip.ParseAddrPort(value)
		if err != nil {
			addr, err := netip.ParseAddr(value)
			if err != nil {
				return nil
			}
			endpoint = netip.AddrPortFrom(addr, 53)
		}
		addr := endpoint.Addr().Unmap()
		if endpoint.Port() == 0 || endpoint.Addr().Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() {
			return nil
		}
		sources = append(sources, netip.AddrPortFrom(addr, endpoint.Port()).String())
	}
	slices.Sort(sources)
	return slices.Compact(sources)
}

// Keep display-only names and escaped, relative or wildcard labels out
// of correlation and maintenance. Absolute wire names have a 255-byte cap.
func validAbsoluteName(name string) bool {
	if name == "." {
		return true
	}
	if len(name) > 254 || !strings.HasSuffix(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for _, ch := range label {
			if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' {
				continue
			}
			return false
		}
	}
	return true
}

func validCacheApex(apex string) bool {
	return apex != "." && validAbsoluteName(apex) && apex == strings.ToLower(apex)
}

func (c *Client) InvalidateZoneCache(ctx context.Context, apex string) error {
	if !validCacheApex(apex) {
		return connector.ErrValidation
	}
	query := url.Values{"domain": {apex}}
	_, err := c.doWithQueryLimitMode(ctx, http.MethodPut, []string{"cache", "flush"}, query, nil, maxResponseBytes, true)
	return err
}

var _ connector.ZoneCacheInvalidator = (*Client)(nil)
