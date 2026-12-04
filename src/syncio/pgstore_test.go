package syncio

import (
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPostgresSaveWritesManifestTables(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectBegin()
	for _, table := range []string{
		"govel_syncio_order_mapping",
		"govel_syncio_product_mapping",
		"govel_syncio_sync_cursor",
		"govel_syncio_location_map",
		"govel_syncio_attribute_toggle",
		"govel_syncio_connection_destination",
		"govel_syncio_connection",
	} {
		mock.ExpectExec("DELETE FROM " + table).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec("INSERT INTO govel_syncio_connection").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO govel_syncio_connection_destination").WillReturnResult(sqlmock.NewResult(0, 1))
	for range DefaultProductAttributes {
		mock.ExpectExec("INSERT INTO govel_syncio_attribute_toggle").WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectExec("INSERT INTO govel_syncio_location_map").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := &Store{db: db}
	src := "11111111-1111-4111-8111-111111111111"
	dst := "22222222-2222-4222-8222-222222222222"
	if _, err := store.Upsert(Connection{
		Name: "HQ", SourceShopID: src, DestinationShopIDs: []string{dst},
		Enabled: true, InventorySyncEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: dst, SourceLocationID: "10", DestLocationID: "20",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
