package app

import (
	"bytes"
	"encoding/json"
	"github.com/KnightChaser/gdtm/internal/drive"
	"reflect"
	"testing"
	"time"
)

func TestBridgeTypes(t *testing.T) {
	typ := reflect.TypeOf(&App{})
	if _, ok := typ.MethodByName("InitWithDBPath"); ok {
		t.Error("database initialization must not be exposed to JavaScript")
	}
	var visit func(reflect.Type)
	seen := map[reflect.Type]bool{}
	visit = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		if typ == reflect.TypeOf(time.Time{}) {
			t.Error("bridge exposes time.Time instead of a JSON string")
			return
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			visit(typ.Elem())
		case reflect.Struct:
			for i := 0; i < typ.NumField(); i++ {
				if typ.Field(i).IsExported() {
					visit(typ.Field(i).Type)
				}
			}
		}
	}
	for _, name := range []string{"ListDriveFolder", "CreateDriveFolder"} {
		method, ok := typ.MethodByName(name)
		if !ok {
			t.Fatal(name)
		}
		visit(method.Type.Out(0))
	}
}

// TestDriveEntryJSON verifies that the bridge preserves timestamps and metadata.
func TestDriveEntryJSON(t *testing.T) {
	for _, timestamp := range []time.Time{{}, time.Date(2026, 12, 18, 10, 20, 30, 123456789, time.FixedZone("offset", 3600))} {
		entry := drive.RemoteEntry{ID: "fixture", Name: "file", Size: 42, ModifiedTime: timestamp, Parents: []string{"parent"}, CanDownload: true, SHA256Checksum: "digest", SizeMissing: true}
		original, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		view, err := json.Marshal(driveEntryView(entry))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(original, view) {
			t.Fatalf("JSON changed: %s != %s", original, view)
		}
	}
}
