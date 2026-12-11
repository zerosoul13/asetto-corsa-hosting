package content_test

import (
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestScan(t *testing.T) {
	fsys := fstest.MapFS{
		// Kunos cars ship no "author".
		"cars/abarth500/ui/ui_car.json": file(`{"name": "Abarth 500 EsseEsse", "brand": "Abarth"}`),
		// Mod editors write a BOM, raw newlines inside strings and trailing commas.
		"cars/mod_car/ui/ui_car.json": file("\xef\xbb\xbf{\"name\": \"Mod Car\", \"description\": \"line one\n\tline two\", \"author\": \"Someone\", \"version\": \"1.2\", \"tags\": [\"a\", \"b\",],}"),
		// A "ks_" prefix alone is not Kunos.
		"cars/ks_fake/ui/ui_car.json":              file(`{"name": "Fake"}`),
		"cars/broken/ui/ui_car.json":               file(`{"name": `),
		"cars/bathurst_fm7/ui/ui_car.json":         file(`{"name": "Bathurst", "author": "Terra21 & Jim Lloyd"}`),
		"cars/bathurst_fm7_variant/ui/ui_car.json": file(`{"name": "Not on the denylist", "author": "Terra21 & Jim Lloyd"}`),
		"cars/README.txt":                          file("not a car"),

		"tracks/ks_brands_hatch/ui/gp/ui_track.json":     file(`{"name": "Brands Hatch GP", "pitboxes": 30}`),
		"tracks/ks_brands_hatch/ui/indy/ui_track.json":   file(`{"name": "Brands Hatch Indy"}`),
		"tracks/ks_brands_hatch/ui/preview.png":          file(""),
		"tracks/magione/ui/ui_track.json":                file(`{"name": "Magione", "pitboxes": "18"}`),
		"tracks/akina/ui/downhill/ui_track.json":         file(`{"name": "Akina Downhill", "author": "Project Kaido", "version": 1.5}`),
		"tracks/gt_special_route_x/ui/x/ui_track.json":   file(`{"name": "Special Stage Route X", "author": "Polyphony Digital", "version": "1.0"}`),
		"tracks/rt_bannochbrae/ui/normal/ui_track.json":  file(`{"name": "Bannochbrae", "author": "Reboot Team"}`),
		"tracks/rt_bannochbrae/ui/reverse/ui_track.json": file(`{"name": "Bannochbrae Reverse", "author": "Reboot Team, SMS"}`),
		"tracks/fan_track/ui/ui_track.json":              file(`{"name": "Fan Track", "author": "Smsfan Racing", "pitboxes": "lots"}`),
		"tracks/half_broken/ui/a/ui_track.json":          file(`{"name": "A", "author": "Modder"}`),
		"tracks/half_broken/ui/b/ui_track.json":          file(`not json`),
		"tracks/no_ui/models.ini":                        file(""),
	}

	inv, errs := content.Scan(fsys)

	wantCars := []content.Car{
		{ID: "abarth500", Name: "Abarth 500 EsseEsse", Origin: content.Kunos},
		{ID: "bathurst_fm7", Name: "Bathurst", Author: "Terra21 & Jim Lloyd", Origin: content.DoNotShare},
		{ID: "bathurst_fm7_variant", Name: "Not on the denylist", Author: "Terra21 & Jim Lloyd", Origin: content.ThirdParty},
		{ID: "broken", Origin: content.ThirdParty},
		{ID: "ks_fake", Name: "Fake", Origin: content.ThirdParty},
		{ID: "mod_car", Name: "Mod Car", Author: "Someone", Version: "1.2", Origin: content.ThirdParty},
	}
	if !reflect.DeepEqual(inv.Cars, wantCars) {
		t.Errorf("cars:\n got %+v\nwant %+v", inv.Cars, wantCars)
	}

	wantTracks := []content.Track{
		{ID: "akina", Name: "Akina Downhill", Author: "Project Kaido", Version: "1.5", Layouts: []content.Layout{{ID: "downhill", Name: "Akina Downhill"}}, Origin: content.ThirdParty},
		{ID: "fan_track", Name: "Fan Track", Author: "Smsfan Racing", Layouts: []content.Layout{{ID: "", Name: "Fan Track"}}, Origin: content.ThirdParty},
		{ID: "gt_special_route_x", Name: "Special Stage Route X", Author: "Polyphony Digital", Version: "1.0", Layouts: []content.Layout{{ID: "x", Name: "Special Stage Route X"}}, Origin: content.DoNotShare},
		{ID: "half_broken", Name: "A", Author: "Modder", Layouts: []content.Layout{{ID: "a", Name: "A"}, {ID: "b"}}, Origin: content.ThirdParty},
		{ID: "ks_brands_hatch", Name: "Brands Hatch GP", Layouts: []content.Layout{{ID: "gp", Name: "Brands Hatch GP", Pitboxes: 30}, {ID: "indy", Name: "Brands Hatch Indy"}}, Origin: content.Kunos},
		{ID: "magione", Name: "Magione", Layouts: []content.Layout{{ID: "", Name: "Magione", Pitboxes: 18}}, Origin: content.Kunos},
		{ID: "no_ui", Origin: content.ThirdParty},
		// One layout credits SMS, so the whole track is a rip.
		{ID: "rt_bannochbrae", Name: "Bannochbrae", Author: "Reboot Team", Layouts: []content.Layout{{ID: "normal", Name: "Bannochbrae"}, {ID: "reverse", Name: "Bannochbrae Reverse"}}, Origin: content.DoNotShare},
	}
	if !reflect.DeepEqual(inv.Tracks, wantTracks) {
		t.Errorf("tracks:\n got %+v\nwant %+v", inv.Tracks, wantTracks)
	}

	wantErrs := []string{"cars/broken/ui/ui_car.json", "tracks/half_broken/ui/b/ui_track.json", "tracks/no_ui"}
	if len(errs) != len(wantErrs) {
		t.Fatalf("errors = %v, want one each for %q", errs, wantErrs)
	}
	for i, err := range errs {
		if !strings.Contains(err.Error(), wantErrs[i]) {
			t.Errorf("error %d = %v, want it to name %s", i, err, wantErrs[i])
		}
	}
}

func TestScanWithoutCarsOrTracks(t *testing.T) {
	inv, errs := content.Scan(fstest.MapFS{"sfx/GUIDs.txt": file("")})
	if len(inv.Cars) != 0 || len(inv.Tracks) != 0 || len(errs) != 2 {
		t.Fatalf("Scan of a folder with no cars/ or tracks/ = %+v, %v; want empty and two errors", inv, errs)
	}
}

func TestOriginDoNotShareAuthors(t *testing.T) {
	for author, want := range map[string]content.Origin{
		"Polyphony Digital":                  content.DoNotShare,
		"SMS, Reboot Team":                   content.DoNotShare,
		"ripped from TURN 10 by x":           content.DoNotShare,
		"Codemasters":                        content.DoNotShare,
		"Turn10":                             content.ThirdParty,
		"Smsfan":                             content.ThirdParty,
		"Kunos Simulazioni (converted by x)": content.ThirdParty,
		"":                                   content.ThirdParty,
	} {
		fsys := fstest.MapFS{"tracks/t/ui/ui_track.json": file(`{"name": "T", "author": "` + author + `"}`)}
		inv, errs := content.Scan(fsys)
		if len(errs) != 1 { // cars/ is missing
			t.Fatalf("%q: errors %v", author, errs)
		}
		if got := inv.Tracks[0].Origin; got != want {
			t.Errorf("author %q: origin %q, want %q", author, got, want)
		}
	}
}
