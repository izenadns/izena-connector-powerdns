package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/izenadns/izena-connector-interface/connector"
)

const (
	zoneNameserversKey       = "nameservers"
	zoneTransferPrimariesKey = "transfer_primaries"
)

func (c *Client) Capabilities(ctx context.Context) (connector.ServerCapabilities, error) {
	if _, err := c.Probe(ctx); err != nil {
		return connector.ServerCapabilities{}, err
	}
	capabilities := connector.ServerCapabilities{
		Provider:    providerID,
		RecordModel: connector.RecordModelRRsets,
		DNSSEC:      connector.DNSSECCapabilities{Inspect: true, KeyMetadata: true, Signing: connector.SigningUnsupported},
		Actions:     []connector.ZoneAction{connector.ActionNotify, connector.ActionAXFR},
	}
	if features := c.backendFeatures(ctx); features.Write {
		capabilities.ZoneKinds = zoneKindOptions(features)
		capabilities.RecordTypes = creatableRecordTypes()
		capabilities.CustomRecordTypes = true
		capabilities.DNSSEC.Signing = features.Signing
		capabilities.Actions = append([]connector.ZoneAction{connector.ActionRectify}, capabilities.Actions...)
	}
	return capabilities, nil
}

type backendFeatures struct {
	Write         bool
	MetadataWrite bool
	Comments      bool
	Signing       connector.SigningCapability
	reusable      bool
}

// PowerDNS reports the backend configuration for the server, not the
// backend serving a particular zone. Only advertise features common to all
// configured backends. An unavailable or unknown configuration still allows
// the DNS data to be inspected.
func (c *Client) backendFeatures(ctx context.Context) backendFeatures {
	features, _ := c.readBackendFeatures(ctx)
	return features
}

func (c *Client) readBackendFeatures(ctx context.Context) (backendFeatures, error) {
	response, err := c.Do(ctx, http.MethodGet, []string{"config"}, nil)
	if err != nil {
		return backendFeatures{}, err
	}
	var settings []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(response.Body, &settings); err != nil || settings == nil {
		return backendFeatures{}, malformedZone(response.StatusCode, "malformed_server_config")
	}
	values := make(map[string]string, len(settings))
	for _, setting := range settings {
		if _, seen := values[setting.Name]; setting.Name == "launch" && seen {
			return backendFeatures{}, malformedZone(response.StatusCode, "malformed_server_config")
		}
		values[setting.Name] = setting.Value
	}
	backends := strings.FieldsFunc(values["launch"], func(char rune) bool { return char == ',' || unicode.IsSpace(char) })
	if len(backends) == 0 {
		return backendFeatures{}, malformedZone(response.StatusCode, "malformed_server_config")
	}
	return launchFeatures(backends, values), nil
}

func launchFeatures(backends []string, config map[string]string) backendFeatures {
	features := backendFeatures{Write: true, MetadataWrite: true, Comments: true, Signing: connector.SigningSupported}
	for _, instance := range backends {
		backend, _, _ := strings.Cut(instance, ":")
		prefix := strings.ReplaceAll(instance, ":", "-")
		switch backend {
		case "gmysql", "gpgsql", "gsqlite3", "godbc":
			flag := strings.ToLower(config[prefix+"-dnssec"])
			switch flag {
			case "yes", "true", "on", "1":
			case "no", "false", "off", "0":
				features.Signing = connector.SigningUnsupported
			default:
				if features.Signing == connector.SigningSupported {
					features.Signing = connector.SigningUnknown
				}
			}
		case "lmdb":
			// LMDB comments require a separate version check.
			features.Comments = false
		case "bind":
			features.Write = false
			features.Comments = false
			features.Signing = connector.SigningUnsupported
			// The zone API writes metadata through the zone's BIND backend.
			// BIND can persist it only with its own, non-hybrid database.
			hybrid := strings.ToLower(config[prefix+"-hybrid"])
			if strings.TrimSpace(config[prefix+"-dnssec-db"]) == "" ||
				hybrid != "" && hybrid != "no" && hybrid != "false" && hybrid != "off" && hybrid != "0" {
				features.MetadataWrite = false
			}
		default:
			return backendFeatures{}
		}
	}
	return features
}

func (c *Client) zoneBackendFeatures(ctx context.Context) backendFeatures {
	features := c.backendFeatures(ctx)
	if features.Write && !features.Comments {
		// LMDB gained RRset comments in PowerDNS 5.1. Generic SQL backends
		// support comments on both supported versions.
		profile, err := c.Probe(ctx)
		if err != nil {
			return features
		}
		_, remainder, _ := strings.Cut(profile.Version, ".")
		minor, _, _ := strings.Cut(remainder, ".")
		version, err := strconv.ParseUint(minor, 10, 64)
		if err != nil {
			return features
		}
		features.Comments = version >= 1
	}
	features.reusable = features.Signing != ""
	return features
}

func managedRecordTypes() []string {
	return []string{"CDNSKEY", "CDS", "DS", "DLV", "DNSKEY", "KEY", "NSEC", "NSEC3", "NSEC3PARAM", "NXT", "RRSIG", "SIG", "TA"}
}

func zoneCapabilities(kind string, wire zoneMetadataWire, features backendFeatures) *connector.ZoneCapabilities {
	capabilities := &connector.ZoneCapabilities{
		RecordModel:        connector.RecordModelRRsets,
		ViewSOA:            true,
		ManagedRecordTypes: managedRecordTypes(),
		DNSSEC:             connector.DNSSECCapabilities{Signing: connector.SigningUnsupported},
	}
	if wire.DNSSEC != nil || wire.Presigned {
		capabilities.DNSSEC.Inspect = true
		capabilities.DNSSEC.KeyMetadata = true
	}
	ordinary := managedZoneKind(kind)
	capabilities.Settings = zoneSettingFields(wire, ordinary && features.MetadataWrite)
	capabilities.Actions = zoneActions(kind, wire.TransferPrimaries, features.Write)
	if !ordinary || !features.Write {
		return capabilities
	}

	capabilities.DeleteZone = true
	capabilities.UpdateZoneKinds = []string{"native", "primary"}
	if wire.DNSSEC != nil && !wire.Presigned {
		capabilities.DNSSEC.Signing = features.Signing
	}
	if kind == "secondary" {
		capabilities.UpdateZoneKinds = append(capabilities.UpdateZoneKinds, "secondary")
		return capabilities
	}
	capabilities.RecordTypes = creatableRecordTypes()
	capabilities.CustomRecordTypes = true
	capabilities.WriteRRsets = true
	capabilities.TTL = &connector.TTLCapabilities{Minimum: new(int64(0)), Maximum: new(int64(2147483647))}
	capabilities.EditSOA = true
	capabilities.RecordComments = features.Comments
	capabilities.RecordOptions = []connector.RecordOption{{
		SettingField: connector.SettingField{Key: disabledRecordKey, Label: "Disabled", Kind: connector.SettingBoolean},
		Create: &connector.RecordOptionCreation{
			ExcludeTypes: []string{"SOA"}, Default: connector.SettingValue{Boolean: new(false)},
		},
	}}
	return capabilities
}

func zoneKindOptions(features backendFeatures) []connector.ZoneKindOption {
	nameservers := connector.ZoneCreationField{
		Key: zoneNameserversKey, Label: "Nameservers (optional)",
		Description: "Enter fully qualified names separated by spaces or commas.",
		Placeholder: "ns1.example.test. ns2.example.test.",
	}
	primaries := connector.ZoneCreationField{
		Key: zoneTransferPrimariesKey, Label: "Transfer primaries (required)",
		Description: "Enter IP addresses separated by spaces or commas. Append a port when needed.",
		Placeholder: "192.0.2.53", Required: true,
	}
	options := []connector.ZoneKindOption{
		{ID: "native", Label: "Native", Fields: []connector.ZoneCreationField{nameservers}},
		{ID: "primary", Label: "Primary", Fields: []connector.ZoneCreationField{nameservers}},
		{ID: "secondary", Label: "Secondary", Fields: []connector.ZoneCreationField{primaries}},
	}
	if features.MetadataWrite {
		fields := soaCreationFields()
		for i := range options {
			options[i].Fields = append(options[i].Fields, fields...)
		}
	}
	if features.Signing == connector.SigningSupported {
		field := connector.ZoneCreationField{
			Key: zoneDNSSECKey, Label: "Enable DNSSEC",
			Description: "Enter true to enable signing, or leave blank to use the server default.",
		}
		for i := range options {
			options[i].Fields = append(options[i].Fields, field)
		}
	}
	return options
}

// Common named types for the general editor. PowerDNS also accepts other
// presentation-format types. SOA and managed DNSSEC types have dedicated flows.
func creatableRecordTypes() []string {
	return []string{
		"A", "AAAA", "CNAME", "NS", "MX", "SRV", "TXT", "CAA",
		"PTR", "DNAME", "NAPTR", "SVCB", "HTTPS", "URI", "TLSA", "SSHFP",
	}
}

func zoneActions(kind string, transferPrimaries *[]string, canRectify bool) []connector.ZoneAction {
	switch kind {
	case "native":
		if canRectify {
			return []connector.ZoneAction{connector.ActionRectify}
		}
	case "primary":
		if canRectify {
			return []connector.ZoneAction{connector.ActionRectify, connector.ActionNotify}
		}
		return []connector.ZoneAction{connector.ActionNotify}
	case "secondary":
		if transferPrimaries != nil && len(*transferPrimaries) > 0 {
			return []connector.ZoneAction{connector.ActionAXFR}
		}
	}
	return []connector.ZoneAction{}
}
