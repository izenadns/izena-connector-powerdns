package internal

import (
	"context"
	"net/http"
	"slices"

	"github.com/izenadns/izena-connector-interface/connector"
)

func (c *Client) RectifyZone(ctx context.Context, zoneID string) error {
	return c.doZoneAction(ctx, zoneID, connector.ActionRectify, "rectify")
}

func (c *Client) NotifyZone(ctx context.Context, zoneID string) error {
	return c.doZoneAction(ctx, zoneID, connector.ActionNotify, "notify")
}

func (c *Client) AxfrZone(ctx context.Context, zoneID string) error {
	return c.doZoneAction(ctx, zoneID, connector.ActionAXFR, "axfr-retrieve")
}

func (c *Client) doZoneAction(ctx context.Context, zoneID string, action connector.ZoneAction, endpoint string) error {
	metadata, err := c.GetZoneMetadata(ctx, zoneID)
	if err != nil {
		return err
	}
	if !slices.Contains(metadata.Actions, action) {
		if action == connector.ActionRectify && metadata.MutationCapabilitiesUnavailable &&
			(metadata.Kind == "native" || metadata.Kind == "primary") {
			return connector.ErrUnavailable
		}
		return connector.ErrUnsupported
	}
	_, err = c.doWithQueryLimitMode(ctx, http.MethodPut, []string{"zones", zoneID, endpoint}, nil, nil, maxResponseBytes, true)
	return err
}
