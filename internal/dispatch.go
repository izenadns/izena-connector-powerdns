package internal

import (
	"context"
	"encoding/json"

	"github.com/izenadns/izena-connector-interface/abi"
	"github.com/izenadns/izena-connector-interface/connector"
)

// Dispatch maps ABI operations to PowerDNS calls scoped to the requested resource.
func Dispatch(ctx context.Context, req abi.Request, exchange func(context.Context, abi.HTTPRequest) (Response, error)) (any, error) {
	var provider Provider
	switch req.Operation {
	case abi.Describe:
		return provider.Manifest(), nil
	case abi.PrepareSettings:
		return provider.PrepareSettings(ctx, req.Settings)
	}
	client, err := GuestClient(req.Settings, func(request abi.HTTPRequest) bool {
		return allowedRequest(req, request)
	}, exchange)
	if err != nil {
		return nil, err
	}
	switch req.Operation {
	case abi.Probe:
		return client.Probe(ctx)
	case abi.Capabilities:
		return client.Capabilities(ctx)

	case abi.ListZonesPage, abi.ListInventoryPage:
		var input connector.PageInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		if req.Operation == abi.ListZonesPage {
			return client.ListZonesPage(ctx, input)
		}
		if _, err := client.Probe(ctx); err != nil {
			return nil, err
		}
		page, err := client.ListZonesPage(ctx, input)
		return connector.InventoryPage{RecordModel: connector.RecordModelRRsets, Page: page}, err
	case abi.GetZoneInventory:
		zone, err := client.getZone(ctx, req.ZoneID, nil)
		return abi.ZoneInventory{Zone: zone}, err
	case abi.GetZone:
		var features backendFeatures
		if len(req.Input) != 0 && json.Unmarshal(req.Input, &features) != nil {
			return nil, connector.ErrValidation
		}
		zone, err := client.getZone(ctx, req.ZoneID, &features)
		detail := abi.ZoneDetail{Zone: zone}
		if err == nil && len(req.Input) == 0 && features.reusable {
			detail.BackendFeatures, err = abi.Marshal(features)
		}
		return detail, err
	case abi.GetZoneMetadata:
		return client.GetZoneMetadata(ctx, req.ZoneID)
	case abi.CheckZoneExists:
		return nil, client.CheckZoneExists(ctx, req.ZoneID)
	case abi.CreateZone:
		var input connector.ZoneCreateInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		return client.CreateZone(ctx, input)
	case abi.UpdateZone:
		var input connector.ZoneUpdateInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		return client.UpdateZone(ctx, req.ZoneID, input)
	case abi.DeleteZone:
		return nil, client.DeleteZone(ctx, req.ZoneID)

	case abi.GetZoneSettings:
		return client.GetZoneSettings(ctx, req.ZoneID)
	case abi.PatchZoneSettings:
		var patch connector.ZoneSettingsPatch
		if err := json.Unmarshal(req.Input, &patch); err != nil {
			return nil, connector.ErrValidation
		}
		return nil, client.PatchZoneSettings(ctx, req.ZoneID, patch)

	case abi.ListRRsetsPage:
		return nil, connector.ErrUnsupported
	case abi.GetRRset:
		return client.GetRRset(ctx, req.ZoneID, req.Name, req.Type)
	case abi.ReplaceRRset:
		var input connector.RRsetReplaceInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		return nil, client.ReplaceRRset(ctx, req.ZoneID, input)
	case abi.DeleteRRset:
		return nil, client.DeleteRRset(ctx, req.ZoneID, req.Name, req.Type)
	case abi.GetRRsetByID, abi.ReplaceRRsetByID, abi.DeleteRRsetByID:
		return nil, connector.ErrUnsupported

	case abi.ListRecords:
		return client.ListRecords(ctx, req.ZoneID)
	case abi.ListRecordsPage:
		return nil, connector.ErrUnsupported
	case abi.GetRecord:
		return client.GetRecord(ctx, req.ZoneID, req.RecordID)
	case abi.CreateRecord:
		var input connector.IndividualRecordInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		return client.CreateRecord(ctx, req.ZoneID, input)
	case abi.UpdateRecord:
		var input connector.IndividualRecordInput
		if err := json.Unmarshal(req.Input, &input); err != nil {
			return nil, connector.ErrValidation
		}
		return client.UpdateRecord(ctx, req.ZoneID, req.RecordID, input)
	case abi.DeleteRecord:
		return nil, client.DeleteRecord(ctx, req.ZoneID, req.RecordID)

	case abi.SubmitRecordBatch, abi.GetRecordBatchStatus:
		return nil, connector.ErrUnsupported

	case abi.GetDNSSEC:
		return client.GetDNSSEC(ctx, req.ZoneID)
	case abi.SetDNSSEC:
		var enabled bool
		if err := json.Unmarshal(req.Input, &enabled); err != nil {
			return nil, connector.ErrValidation
		}
		return nil, client.SetDNSSEC(ctx, req.ZoneID, enabled)

	case abi.InvalidateZoneCache:
		return nil, client.InvalidateZoneCache(ctx, req.Name)
	case abi.RectifyZone:
		return nil, client.RectifyZone(ctx, req.ZoneID)
	case abi.NotifyZone:
		return nil, client.NotifyZone(ctx, req.ZoneID)
	case abi.AxfrZone:
		return nil, client.AxfrZone(ctx, req.ZoneID)
	default:
		return nil, connector.ErrUnsupported
	}
}
