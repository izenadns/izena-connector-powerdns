package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/izenadns/izena-connector-interface/connector"
)

const zoneDNSSECKey = "dnssec"

type zoneCreateWire struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Nameservers []string `json:"nameservers,omitempty"`
	Masters     []string `json:"masters,omitempty"`
	SOAEditAPI  string   `json:"soa_edit_api,omitempty"`
	DNSSEC      *bool    `json:"dnssec,omitempty"`
	SOAEdit     string   `json:"soa_edit,omitempty"`
}

type zoneUpdateWire struct {
	Kind string `json:"kind"`
}

func (c *Client) CreateZone(ctx context.Context, input connector.ZoneCreateInput) (connector.Zone, error) {
	kind, err := upstreamZoneKind(input.Kind)
	if err != nil {
		return connector.Zone{}, err
	}
	settings, err := zoneCreationValues(input.Kind, input.Settings)
	if err != nil {
		return connector.Zone{}, err
	}
	sources := sourceAddresses(settings.Masters)
	if input.Kind == connector.RoleSecondary && len(sources) == 0 {
		return connector.Zone{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_transfer_primaries"}
	}
	settings.Name, settings.Kind = input.Name, kind
	body, _ := json.Marshal(settings)
	response, err := c.Do(ctx, http.MethodPost, []string{"zones"}, body)
	if err != nil {
		return connector.Zone{}, err
	}
	var wire zoneWire
	if err := json.Unmarshal(response.Body, &wire); err != nil {
		return connector.Zone{}, malformedZone(response.StatusCode, "malformed_created_zone")
	}
	zone, err := decodeZone(wire, response.StatusCode, "", true)
	if err != nil {
		return connector.Zone{}, err
	}
	if !strings.EqualFold(zone.Name, input.Name) || zone.Kind != input.Kind ||
		input.Kind == connector.RoleSecondary && (zone.Transfer == nil || !slices.Equal(zone.Transfer.Sources, sources)) {
		return connector.Zone{}, malformedZone(response.StatusCode, "unexpected_created_zone")
	}
	return zone, nil
}

func (c *Client) UpdateZone(ctx context.Context, id string, input connector.ZoneUpdateInput) (connector.ZoneUpdateResult, error) {
	if err := validateZoneID(id); err != nil {
		return connector.ZoneUpdateResult{}, err
	}
	kind, err := upstreamZoneKind(input.Kind)
	if err != nil {
		return connector.ZoneUpdateResult{}, err
	}
	current, err := c.requireOrdinaryZone(ctx, id)
	if err != nil {
		return connector.ZoneUpdateResult{}, err
	}
	if input.Kind == "secondary" {
		if current.Kind != input.Kind {
			return connector.ZoneUpdateResult{Previous: &current}, &connector.Error{
				Kind:   connector.ErrUnsupported,
				Code:   "secondary_conversion_unsupported",
				Detail: "Converting to secondary requires transfer primaries. Create a secondary with transfer primaries or configure the existing zone directly in PowerDNS.",
			}
		}
		// Reapplying the kind of an existing secondary can reset its transfers.
		return connector.ZoneUpdateResult{Previous: &current}, nil
	}
	body, _ := json.Marshal(zoneUpdateWire{Kind: kind})
	_, err = c.Do(ctx, http.MethodPut, []string{"zones", id}, body)
	return connector.ZoneUpdateResult{Attempted: true, Previous: &current}, err
}

func zoneCreationValues(kind string, settings map[string][]string) (zoneCreateWire, error) {
	key := zoneNameserversKey
	if kind == "secondary" {
		key = zoneTransferPrimariesKey
	}
	values := settings[key]
	if len(values) > 32 || kind == "secondary" && len(values) == 0 {
		return zoneCreateWire{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_zone_settings"}
	}
	var wire zoneCreateWire
	for setting, entries := range settings {
		if setting == key {
			continue
		}
		if setting == zoneDNSSECKey && len(entries) == 1 && (entries[0] == "true" || entries[0] == "false") {
			wire.DNSSEC = new(entries[0] == "true")
			continue
		}
		if len(entries) != 1 || !validSOASetting(setting, entries[0]) {
			return zoneCreateWire{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_zone_settings"}
		}
		switch setting {
		case soaEditAPIKey:
			wire.SOAEditAPI = entries[0]
		case soaEditKey:
			wire.SOAEdit = entries[0]
		}
	}
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > 255 || strings.ContainsAny(value, " \t\x00\r\n/\\?#") {
			return zoneCreateWire{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_zone_setting_value"}
		}
		if kind != "secondary" {
			value = strings.TrimSuffix(value, ".") + "."
			for _, label := range strings.Split(strings.TrimSuffix(value, "."), ".") {
				if label == "" || utf8.RuneCountInString(label) > 63 {
					return zoneCreateWire{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_nameserver"}
				}
			}
			if utf8.RuneCountInString(value) > 255 {
				return zoneCreateWire{}, &connector.Error{Kind: connector.ErrValidation, Code: "invalid_nameserver"}
			}
		}
		normalized = append(normalized, value)
	}
	if kind == "secondary" {
		wire.Masters = normalized
	} else {
		wire.Nameservers = normalized
	}
	return wire, nil
}

func (c *Client) DeleteZone(ctx context.Context, id string) error {
	metadata, err := c.GetZoneMetadata(ctx, id)
	if err != nil {
		return err
	}
	if !metadata.DeleteZone {
		if metadata.MutationCapabilitiesUnavailable {
			return connector.ErrUnavailable
		}
		return connector.ErrUnsupported
	}
	_, err = c.Do(ctx, http.MethodDelete, []string{"zones", id}, nil)
	return err
}

func upstreamZoneKind(value string) (string, error) {
	switch value {
	case "native":
		return "Native", nil
	case "primary":
		return "Master", nil
	case "secondary":
		return "Slave", nil
	default:
		return "", &connector.Error{Kind: connector.ErrValidation, Code: "invalid_zone_kind"}
	}
}

var _ connector.ZoneMutator = (*Client)(nil)
