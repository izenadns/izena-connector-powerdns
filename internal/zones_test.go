package internal

import (
	"errors"
	"testing"

	"github.com/izenadns/izena-connector-interface/connector"
)

func TestZoneReadsUseOpaqueIDs(t *testing.T) {
	client := Client{}
	page, err := client.ListZonesPage(t.Context(), connector.PageInput{Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != exampleZoneID || page.NextCursor != "" {
		t.Fatalf("ListZonesPage() = %+v, %v", page, err)
	}
	if _, err := client.GetZone(t.Context(), exampleZone); !errors.Is(err, connector.ErrNotFound) {
		t.Fatalf("GetZone() by name = %v, want not found", err)
	}
	if _, err := client.GetZoneMetadata(t.Context(), "missing"); !errors.Is(err, connector.ErrNotFound) {
		t.Fatalf("GetZoneMetadata() = %v, want not found", err)
	}
}
