package appstore

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/majd/ipatool/v2/pkg/util/operatingsystem"
	"howett.net/plist"
)

func TestDownloadArtworkAndIncludeInIPA(t *testing.T) {
	requests := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = io.WriteString(w, "artwork bytes")
	}))
	defer server.Close()

	store := &appstore{httpClient: newDownloadTestClient(), os: operatingsystem.New()}
	for _, url := range []string{"", server.URL} {
		data, err := store.downloadArtwork(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}

		if url == "" && (len(data) != 0 || requests != 0) {
			t.Fatal("artwork was downloaded without a URL")
		}

		if url != "" && string(data) != "artwork bytes" {
			t.Fatal("artwork missing")
		}

		path := filepath.Join(t.TempDir(), "source.zip")

		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}

		writer := zip.NewWriter(file)
		if _, err := writer.Create("Payload/App.app/"); err != nil {
			t.Fatal(err)
		}

		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}

		if err := file.Close(); err != nil {
			t.Fatal(err)
		}

		if err := store.applyPatches(downloadItemResult{Metadata: map[string]interface{}{}}, Account{}, path, path+".ipa", data); err != nil {
			t.Fatal(err)
		}

		reader, err := zip.OpenReader(path + ".ipa")
		if err != nil {
			t.Fatal(err)
		}

		found := false

		for _, entry := range reader.File {
			if entry.Name != "iTunesArtwork" {
				continue
			}

			found = true

			r, err := entry.Open()
			if err != nil {
				t.Fatal(err)
			}

			actual, err := io.ReadAll(r)
			r.Close()

			if err != nil || string(actual) != "artwork bytes" {
				t.Fatalf("artwork = %q; %v", actual, err)
			}
		}

		reader.Close()

		if found != (url != "") {
			t.Fatal("incorrect artwork presence")
		}
	}
}

func TestDownloadArtworkRejectsFailedResponse(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	store := &appstore{httpClient: newDownloadTestClient()}
	if _, err := store.downloadArtwork(context.Background(), server.URL); err == nil {
		t.Fatal("accepted error page as artwork")
	}

	if data, err := store.downloadArtwork(context.Background(), ""); err != nil || len(data) != 0 {
		t.Fatal("missing artwork URL should be skipped")
	}
}

func TestApplyPatchesWithSinfsSinglePass(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.zip")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	writer := zip.NewWriter(file)
	if _, err := writer.Create("Payload/Demo.app/"); err != nil {
		t.Fatal(err)
	}

	infoWriter, err := writer.Create("Payload/Demo.app/Info.plist")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(infoWriter, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>CFBundleExecutable</key><string>DemoBin</string></dict></plist>`); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	store := &appstore{os: operatingsystem.New()}
	item := downloadItemResult{
		Metadata: map[string]interface{}{"bundleShortVersionString": "1.0"},
		Sinfs:    []Sinf{{ID: 1, Data: []byte("sinf-bytes")}},
	}

	dst := path + ".ipa"
	if err := store.applyPatchesWithSinfs(item, Account{Email: "user@example.com"}, path, dst, []byte("art"), true); err != nil {
		t.Fatal(err)
	}

	reader, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	entries := make(map[string]string, len(reader.File))

	for _, entry := range reader.File {
		r, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}

		data, err := io.ReadAll(r)
		r.Close()

		if err != nil {
			t.Fatal(err)
		}

		entries[entry.Name] = string(data)
	}

	if entries["iTunesArtwork"] != "art" {
		t.Fatalf("iTunesArtwork = %q, want %q", entries["iTunesArtwork"], "art")
	}

	if _, ok := entries["iTunesMetadata.plist"]; !ok {
		t.Fatal("iTunesMetadata.plist missing")
	}

	if entries["Payload/Demo.app/SC_Info/DemoBin.sinf"] != "sinf-bytes" {
		t.Fatalf("sinf = %q, want %q", entries["Payload/Demo.app/SC_Info/DemoBin.sinf"], "sinf-bytes")
	}
}

func TestBuildPurchaseMetadataRecordsAppStorePurchaser(t *testing.T) {
	purchaseAt := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	acc := Account{
		Email:               "user@example.com",
		Name:                "Jane Doe",
		DirectoryServicesID: "123456789",
		StoreFront:          "143465-19,29",
	}
	source := map[string]interface{}{
		"itemId":                   "444934666",
		"bundleShortVersionString": "9.5.5",
	}

	got := buildPurchaseMetadata(source, acc, purchaseAt)

	if _, mutated := source["com.apple.iTunesStore.downloadInfo"]; mutated {
		t.Fatal("buildPurchaseMetadata mutated source map")
	}

	if got["appleId"] != "user@example.com" || got["apple-id"] != "user@example.com" || got["userName"] != "user@example.com" {
		t.Fatalf("unexpected account identity fields: %#v", got)
	}

	if got["DSPersonID"] != uint64(123456789) || got["downloader-id"] != uint64(123456789) || got["purchaser-id"] != uint64(123456789) {
		t.Fatalf("unexpected top-level DSID fields: %#v", got)
	}

	if got["itemId"] != uint64(444934666) {
		t.Fatalf("itemId = %#v, want uint64(444934666)", got["itemId"])
	}

	if got["purchaseDate"] != purchaseAt {
		t.Fatalf("purchaseDate = %#v, want %v", got["purchaseDate"], purchaseAt)
	}

	dlInfo, ok := got["com.apple.iTunesStore.downloadInfo"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing com.apple.iTunesStore.downloadInfo: %#v", got)
	}

	if dlInfo["purchaseDate"] != "2026-12-30T05:00:00Z" {
		t.Fatalf("downloadInfo.purchaseDate = %#v", dlInfo["purchaseDate"])
	}

	accInfo, ok := dlInfo["accountInfo"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing accountInfo: %#v", dlInfo)
	}

	if accInfo["AppleID"] != "user@example.com" ||
		accInfo["UserName"] != "user@example.com" ||
		accInfo["DSPersonID"] != uint64(123456789) ||
		accInfo["PurchaserID"] != uint64(123456789) ||
		accInfo["DownloaderID"] != uint64(123456789) ||
		accInfo["FamilyID"] != uint64(0) ||
		accInfo["FirstName"] != "Jane" ||
		accInfo["LastName"] != "Doe" ||
		accInfo["AccountStoreFront"] != "143465-19,29" {
		t.Fatalf("unexpected accountInfo: %#v", accInfo)
	}

	encoded, err := plist.Marshal(got, plist.BinaryFormat)
	if err != nil || len(encoded) == 0 {
		t.Fatalf("failed to marshal binary plist: %v", err)
	}
}

func TestNoParallelDownloadUsesSingleRequest(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "single.ipa.tmp")
	const totalSize = int64(parallelDownloadThreshold) + 1024
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("ETag", `"fixture"`)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", totalSize-1, totalSize))
		w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
		w.WriteHeader(http.StatusPartialContent)

		chunk := make([]byte, 1<<20)
		remaining := totalSize
		for remaining > 0 {
			n := int64(len(chunk))
			if remaining < n {
				n = remaining
			}

			if _, err := w.Write(chunk[:n]); err != nil {
				return
			}

			remaining -= n
		}
	}))
	defer server.Close()

	store := &appstore{httpClient: newDownloadTestClient(), os: operatingsystem.New()}
	if err := store.downloadFileWithOptions(t.Context(), server.URL, dst, nil, false); err != nil {
		t.Fatalf("downloadFileWithOptions() failed: %v", err)
	}

	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}

	info, err := os.Stat(dst)
	if err != nil || info.Size() != totalSize {
		t.Fatalf("downloaded file stat = %v, err = %v; want size %d", info, err, totalSize)
	}

	if _, err := os.Stat(downloadPartsPath(dst)); !os.IsNotExist(err) {
		t.Fatalf("unexpected parts directory: %v", err)
	}
}
