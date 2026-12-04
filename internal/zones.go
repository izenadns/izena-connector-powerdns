package internal

import (
	"context"

	"github.com/izenadns/izena-connector-interface/connector"
)

const (
	exampleZoneID = "example-zone"
	exampleZone   = "example.test."
)

func (c *Client) ListZonesPage(ctx context.Context, input connector.PageInput) (connector.Page[connector.ZoneMetadata], error) {
	if input.Limit <= 0 || input.Cursor != "" {
		return connector.Page[connector.ZoneMetadata]{}, connector.ErrValidation
	}
	metadata, err := c.GetZoneMetadata(ctx, exampleZoneID)
	if err != nil {
		return connector.Page[connector.ZoneMetadata]{}, err
	}
	return connector.Page[connector.ZoneMetadata]{Items: []connector.ZoneMetadata{metadata}}, nil
}

func (c *Client) GetZone(ctx context.Context, id string) (connector.Zone, error) {
	if id != exampleZoneID {
		return connector.Zone{}, connector.ErrNotFound
	}
	return zone(), nil
}

func (c *Client) CheckZoneExists(_ context.Context, id string) error {
	if id != exampleZoneID {
		return connector.ErrNotFound
	}
	return nil
}

func (c *Client) GetZoneMetadata(ctx context.Context, id string) (connector.ZoneMetadata, error) {
	if id != exampleZoneID {
		return connector.ZoneMetadata{}, connector.ErrNotFound
	}
	return connector.ZoneMetadata{ID: exampleZoneID, Name: exampleZone, Kind: "example"}, nil
}

func zone() connector.Zone {
	return connector.Zone{
		ID: exampleZoneID, Name: exampleZone, Kind: "example", RRsets: []connector.RRset{rrset()},
		Capabilities: &connector.ZoneCapabilities{
			RecordModel: connector.RecordModelRRsets,
			RecordTypes: []string{"A"}, DNSSEC: unsupportedDNSSEC(),
		},
	}
}
