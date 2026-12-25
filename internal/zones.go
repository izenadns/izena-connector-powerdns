package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/izenadns/izena-connector-interface/connector"
)

type zoneWire struct {
	zoneMetadataWire
	RRsets *[]rrsetWire `json:"rrsets"`
}

type zoneMetadataWire struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	View              string    `json:"view"`
	Variant           string    `json:"variant"`
	Kind              string    `json:"kind"`
	Serial            *int64    `json:"serial"`
	TransferPrimaries *[]string `json:"masters"`
	SOAEditAPI        *string   `json:"soa_edit_api"`
	SOAEdit           *string   `json:"soa_edit"`
	DNSSEC            *bool     `json:"dnssec"`
	Presigned         bool      `json:"presigned"`
}

func (c *Client) ListZonesPage(ctx context.Context, input connector.PageInput) (connector.Page[connector.ZoneMetadata], error) {
	var page connector.Page[connector.ZoneMetadata]
	if input.Limit <= 0 || input.Cursor != "" {
		return page, connector.ErrValidation
	}
	response, err := c.doWithQueryLimit(ctx, http.MethodGet, []string{"zones"}, nil, nil, maxLargeResponseBytes)
	if err != nil {
		return page, err
	}
	var wire []zoneMetadataWire
	if err := json.Unmarshal(response.Body, &wire); err != nil || wire == nil {
		return page, malformedZone(response.StatusCode, "malformed_zone_list")
	}
	page.Items = make([]connector.ZoneMetadata, 0, len(wire))
	for _, item := range wire {
		zone, err := decodeZoneMetadata(item, response.StatusCode, "")
		if err != nil {
			return connector.Page[connector.ZoneMetadata]{}, err
		}
		page.Items = append(page.Items, zone)
	}
	return page, nil
}

func (c *Client) GetZone(ctx context.Context, id string) (connector.Zone, error) {
	return c.getZone(ctx, id, &backendFeatures{})
}

func (c *Client) getZone(ctx context.Context, id string, features *backendFeatures) (connector.Zone, error) {
	if err := validateZoneID(id); err != nil {
		return connector.Zone{}, err
	}
	response, err := c.doWithQueryLimit(ctx, http.MethodGet, []string{"zones", id}, nil, nil, maxLargeResponseBytes)
	if err != nil {
		return connector.Zone{}, err
	}
	var wire zoneWire
	if err := json.Unmarshal(response.Body, &wire); err != nil {
		return connector.Zone{}, malformedZone(response.StatusCode, "malformed_zone")
	}
	zone, err := decodeZone(wire, response.StatusCode, id, true)
	if err != nil {
		return connector.Zone{}, err
	}
	if features != nil {
		if features.Signing == "" {
			*features = c.zoneBackendFeatures(ctx)
		}
		zone.Capabilities = zoneCapabilities(zone.Kind, wire.zoneMetadataWire, *features)
		if !managedZoneKind(zone.Kind) {
			// A consumer can exist before it has transferred a zone apex.
			zone.Capabilities.ViewSOA = slices.ContainsFunc(zone.RRsets, func(rrset connector.RRset) bool {
				return rrset.Type == "SOA" && strings.EqualFold(rrset.Name, zone.Name)
			})
		}
	}
	if zone.DNSSEC != nil {
		status := connector.DNSSEC{Enabled: *zone.DNSSEC}
		if status.Enabled && !wire.Presigned {
			keys, err := c.readDNSSECKeys(ctx, id, status)
			if err != nil {
				if ctx.Err() != nil {
					return connector.Zone{}, err
				}
				zone.RecordInventoryIncomplete = true
			} else {
				status = keys
			}
		} else if !wire.Presigned {
			status.Active = new(false)
		}
		zone.DNSSECDetails = &status
		var keys []string
		for _, key := range status.Keys {
			if key.Published && key.DNSKEY != "" {
				keys = append(keys, key.DNSKEY)
			}
		}
		if len(keys) > 0 {
			zone.PublishedRRsets = []connector.PublishedRRset{{Name: zone.Name, Type: "DNSKEY", Records: keys}}
		}
	}
	return zone, nil
}

func (c *Client) CheckZoneExists(ctx context.Context, id string) error {
	_, _, err := c.readZoneMetadata(ctx, id)
	return err
}

func (c *Client) GetZoneMetadata(ctx context.Context, id string) (connector.ZoneMetadata, error) {
	wire, metadata, err := c.readZoneMetadata(ctx, id)
	if err != nil {
		return connector.ZoneMetadata{}, err
	}
	if managedZoneKind(metadata.Kind) {
		features, err := c.readBackendFeatures(ctx)
		if err != nil && ctx.Err() != nil {
			return connector.ZoneMetadata{}, err
		}
		metadata.MutationCapabilitiesUnavailable = err != nil
		metadata.DeleteZone = features.Write
	}
	metadata.Actions = zoneActions(metadata.Kind, wire.TransferPrimaries, metadata.DeleteZone)
	return metadata, nil
}

func (c *Client) readZoneMetadata(ctx context.Context, id string) (zoneMetadataWire, connector.ZoneMetadata, error) {
	var wire zoneMetadataWire
	if err := validateZoneID(id); err != nil {
		return wire, connector.ZoneMetadata{}, err
	}
	query := url.Values{"rrsets": {"false"}}
	response, err := c.doWithQueryLimit(ctx, http.MethodGet, []string{"zones", id}, query, nil, maxResponseBytes)
	if err != nil {
		return wire, connector.ZoneMetadata{}, err
	}
	if err := json.Unmarshal(response.Body, &wire); err != nil {
		return wire, connector.ZoneMetadata{}, malformedZone(response.StatusCode, "malformed_zone_metadata")
	}
	metadata, err := decodeZoneMetadata(wire, response.StatusCode, id)
	return wire, metadata, err
}

func decodeZoneMetadata(wire zoneMetadataWire, status int, expectedID string) (connector.ZoneMetadata, error) {
	if !validText(wire.ID, 255) || (expectedID != "" && wire.ID != expectedID) {
		return connector.ZoneMetadata{}, malformedZone(status, "invalid_zone_id")
	}
	if !validText(wire.Name, 255) {
		return connector.ZoneMetadata{}, malformedZone(status, "invalid_zone_name")
	}
	if !validText(wire.Kind, 64) {
		return connector.ZoneMetadata{}, malformedZone(status, "invalid_zone_kind")
	}
	kind := normalizeZoneKind(wire.Kind)
	if wire.Serial != nil && *wire.Serial < 0 {
		return connector.ZoneMetadata{}, malformedZone(status, "invalid_zone_serial")
	}
	dnssec := wire.DNSSEC
	if wire.Presigned {
		dnssec = new(true)
	}
	metadata := connector.ZoneMetadata{ID: wire.ID, Name: wire.Name, Kind: kind, Serial: wire.Serial, DNSSEC: dnssec}
	metadata.Transfer, metadata.CacheApex = zoneScope(kind, wire)
	return metadata, nil
}

var _ connector.ZoneReader = (*Client)(nil)

func decodeZone(wire zoneWire, status int, expectedID string, requireRRsets bool) (connector.Zone, error) {
	metadata, err := decodeZoneMetadata(wire.zoneMetadataWire, status, expectedID)
	if err != nil {
		return connector.Zone{}, err
	}
	if wire.RRsets == nil && requireRRsets {
		return connector.Zone{}, malformedZone(status, "missing_rrsets")
	}
	rrsets := make([]connector.RRset, 0)
	if wire.RRsets != nil {
		rrsets = make([]connector.RRset, 0, len(*wire.RRsets))
		for _, value := range *wire.RRsets {
			mapped, err := decodeRRset(value, status)
			if err != nil {
				return connector.Zone{}, err
			}
			rrsets = append(rrsets, mapped)
		}
	}
	return connector.Zone{
		ID: metadata.ID, Name: metadata.Name, Kind: metadata.Kind, Serial: metadata.Serial,
		RRsets: rrsets, DNSSEC: metadata.DNSSEC, Transfer: metadata.Transfer, CacheApex: metadata.CacheApex,
	}, nil
}

func normalizeZoneKind(value string) string {
	kind := strings.ToLower(strings.TrimSpace(value))
	switch kind {
	case "master":
		return "primary"
	case "slave":
		return "secondary"
	default:
		return kind
	}
}

func managedZoneKind(kind string) bool {
	return kind == "native" || kind == "primary" || kind == "secondary"
}

func (c *Client) requireOrdinaryZone(ctx context.Context, id string) (connector.ZoneMetadata, error) {
	_, metadata, err := c.readZoneMetadata(ctx, id)
	if err != nil {
		return connector.ZoneMetadata{}, err
	}
	if !managedZoneKind(metadata.Kind) {
		return connector.ZoneMetadata{}, connector.ErrUnsupported
	}
	return metadata, nil
}

func validateZoneID(value string) error {
	if !validText(value, 255) || strings.ContainsAny(value, "/\\?#\r\n") {
		return &connector.Error{Kind: connector.ErrValidation, Code: "invalid_zone_id"}
	}
	return nil
}

func validText(value string, max int) bool {
	if strings.TrimSpace(value) == "" || !utf8.ValidString(value) || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	return utf8.RuneCountInString(value) <= max
}

func malformedZone(status int, code string) error {
	return &connector.Error{Kind: connector.ErrMalformed, StatusCode: status, Code: code}
}
