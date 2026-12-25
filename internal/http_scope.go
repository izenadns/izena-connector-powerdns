package internal

import (
	"net/http"

	"github.com/izenadns/izena-connector-interface/abi"
)

func allowedRequest(call abi.Request, request abi.HTTPRequest) bool {
	method, parts := request.Method, request.Parts
	zone := len(parts) >= 2 && parts[0] == "zones" && parts[1] == call.ZoneID && call.ZoneID != ""
	zoneResource := zone && len(parts) == 2
	collection := len(parts) == 1 && parts[0] == "zones"
	config := len(parts) == 1 && parts[0] == "config"
	switch call.Operation {
	case abi.Probe:
		return method == http.MethodGet && len(parts) == 0
	case abi.Capabilities:
		return method == http.MethodGet && (len(parts) == 0 || config)
	case abi.GetZone:
		return method == http.MethodGet && (zoneResource || len(parts) == 0 || config || zone && len(parts) == 3 && parts[2] == "cryptokeys")
	case abi.ListInventoryPage:
		return method == http.MethodGet && (len(parts) == 0 || collection)
	case abi.ListZonesPage:
		return method == http.MethodGet && collection
	case abi.CheckZoneExists:
		return method == http.MethodGet && zoneResource && request.Query.Get("rrsets") == "false"
	case abi.GetZoneMetadata:
		return method == http.MethodGet && (zoneResource || config)
	case abi.GetRRset, abi.GetZoneSettings:
		return method == http.MethodGet && zoneResource
	case abi.GetDNSSEC, abi.GetZoneInventory:
		return method == http.MethodGet && (zoneResource || (zone && len(parts) == 3 && parts[2] == "cryptokeys"))
	case abi.SetDNSSEC:
		return zoneResource && (method == http.MethodGet || method == http.MethodPut)
	case abi.PatchZoneSettings:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodPut && zoneResource
	case abi.CreateZone:
		return method == http.MethodPost && collection
	case abi.UpdateZone:
		return zoneResource && (method == http.MethodGet || method == http.MethodPut)
	case abi.DeleteZone:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodDelete && zoneResource
	case abi.ReplaceRRset, abi.DeleteRRset:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodPatch && zoneResource
	case abi.InvalidateZoneCache:
		return method == http.MethodPut && len(parts) == 2 && parts[0] == "cache" && parts[1] == "flush" &&
			request.Action && len(request.Body) == 0 && len(request.Query) == 1 && len(request.Query["domain"]) == 1 &&
			validCacheApex(call.Name) && request.Query.Get("domain") == call.Name
	case abi.RectifyZone:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodPut && zone && len(parts) == 3 && parts[2] == "rectify"
	case abi.NotifyZone:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodPut && zone && len(parts) == 3 && parts[2] == "notify"
	case abi.AxfrZone:
		return method == http.MethodGet && (zoneResource || config) || method == http.MethodPut && zone && len(parts) == 3 && parts[2] == "axfr-retrieve"
	default:
		return false
	}
}
