package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/izenadns/izena-connector-interface/connector"
)

const (
	soaEditAPIKey = "soa_edit_api"
	soaEditKey    = "soa_edit"
)

func soaSettingFields() []connector.SettingField {
	return []connector.SettingField{
		{
			Key: soaEditAPIKey, Label: "SOA serial policy for API changes", Kind: connector.SettingEnum, Resettable: true,
			Options: []connector.SettingOption{
				{Value: "DEFAULT", Label: "Date-based serial"},
				{Value: "INCREASE", Label: "Increase by one"},
				{Value: "EPOCH", Label: "Unix timestamp"},
				{Value: "SOA-EDIT", Label: "Use serving policy"},
				{Value: "SOA-EDIT-INCREASE", Label: "Use serving policy with increment fallback"},
			},
		},
		{
			Key: soaEditKey, Label: "SOA serial policy when serving", Kind: connector.SettingEnum, Resettable: true,
			Options: []connector.SettingOption{
				{Value: "INCREMENT-WEEKS", Label: "Add weeks since Unix epoch"},
				{Value: "INCEPTION-EPOCH", Label: "Signature inception timestamp"},
				{Value: "INCEPTION-INCREMENT", Label: "Date-based signature inception"},
				{Value: "EPOCH", Label: "Unix timestamp"},
				{Value: "NONE", Label: "Disable serving policy"},
			},
		},
	}
}

func soaCreationFields() []connector.ZoneCreationField {
	var fields []connector.ZoneCreationField
	for _, setting := range soaSettingFields() {
		values := make([]string, 0, len(setting.Options))
		for _, option := range setting.Options {
			values = append(values, option.Value)
		}
		fields = append(fields, connector.ZoneCreationField{
			Key: setting.Key, Label: setting.Label,
			Description: "Enter one of " + strings.Join(values, ", ") + ". Leave blank to use the server default.",
		})
	}
	return fields
}

func validSOASetting(key, value string) bool {
	return slices.ContainsFunc(soaSettingFields(), func(field connector.SettingField) bool {
		return field.Key == key && slices.ContainsFunc(field.Options, func(option connector.SettingOption) bool {
			return option.Value == value
		})
	})
}

func (c *Client) GetZoneSettings(ctx context.Context, zoneID string) (connector.ZoneSettings, error) {
	wire, _, err := c.readZoneMetadata(ctx, zoneID)
	if err != nil {
		return connector.ZoneSettings{}, err
	}

	settings := connector.ZoneSettings{Values: make(map[string]connector.SettingValue)}
	for _, key := range []string{soaEditAPIKey, soaEditKey} {
		if value := zoneSettingValue(wire, key); value != nil && *value != "" {
			settings.Values[key] = connector.SettingValue{String: value}
		}
	}
	return settings, nil
}

func (c *Client) PatchZoneSettings(ctx context.Context, zoneID string, patch connector.ZoneSettingsPatch) error {
	if err := validateZoneID(zoneID); err != nil {
		return err
	}
	fields := soaSettingFields()
	settings := make(map[string]string, len(fields))
	for key, value := range patch.Set {
		if value.String == nil || value.Boolean != nil || value.Integer != nil || value.StringList != nil ||
			!validSOASetting(key, *value.String) {
			return connector.ErrValidation
		}
		settings[key] = *value.String
	}
	for _, key := range patch.Reset {
		if _, exists := settings[key]; exists || !slices.ContainsFunc(fields, func(field connector.SettingField) bool {
			return field.Key == key && field.Resettable
		}) {
			return connector.ErrValidation
		}
		settings[key] = ""
	}
	if len(settings) == 0 {
		return nil
	}
	wire, zone, err := c.readZoneMetadata(ctx, zoneID)
	if err != nil {
		return err
	}
	if !managedZoneKind(zone.Kind) {
		return connector.ErrUnsupported
	}
	features, err := c.readBackendFeatures(ctx)
	if err != nil {
		return err
	}
	if !features.metadataWrite {
		return connector.ErrUnsupported
	}
	for key := range settings {
		if zoneSettingValue(wire, key) == nil {
			return connector.ErrUnsupported
		}
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if _, err := c.Do(ctx, http.MethodPut, []string{"zones", zoneID}, body); err != nil {
		return err
	}
	current, _, err := c.readZoneMetadata(ctx, zoneID)
	if err != nil {
		return &connector.Error{Kind: connector.ErrUnavailable, Code: "zone_settings_unconfirmed"}
	}
	for key, expected := range settings {
		value := zoneSettingValue(current, key)
		if value == nil && expected != "" || value != nil && *value != expected {
			return &connector.Error{Kind: connector.ErrUnavailable, Code: "zone_settings_unconfirmed"}
		}
	}
	return nil
}

func zoneSettingFields(wire zoneMetadataWire, writable bool) []connector.SettingField {
	var fields []connector.SettingField
	for _, field := range soaSettingFields() {
		if zoneSettingValue(wire, field.Key) != nil {
			field.ReadOnly = !writable
			field.Resettable = field.Resettable && writable
			fields = append(fields, field)
		}
	}
	return fields
}

func zoneSettingValue(wire zoneMetadataWire, key string) *string {
	switch key {
	case soaEditAPIKey:
		return wire.SOAEditAPI
	case soaEditKey:
		return wire.SOAEdit
	default:
		return nil
	}
}

var _ connector.ZoneSettingsOperations = (*Client)(nil)
