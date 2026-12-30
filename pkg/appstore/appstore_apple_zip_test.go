package appstore

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-compressions/lzfse"
	"github.com/majd/ipatool/v2/pkg/util/operatingsystem"
	"howett.net/plist"
)

func buildAppleLZFSEZIP(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(appleLZFSEMethod, func(w io.Writer) (io.WriteCloser, error) {
		return &appleLZFSEWriteCloser{dst: w}, nil
	})

	for name, content := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{
			Name:   name,
			Method: appleLZFSEMethod,
		})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

type appleLZFSEWriteCloser struct {
	dst io.Writer
	buf bytes.Buffer
}

func (w *appleLZFSEWriteCloser) Write(p []byte) (int, error) {
	return w.buf.Write(p)
}

func (w *appleLZFSEWriteCloser) Close() error {
	compressed, err := lzfse.Compress(w.buf.Bytes())
	if err != nil {
		return err
	}

	_, err = w.dst.Write(compressed)

	return err
}

func TestApplyPatchesWithSinfsRewritesAppleLZFSEArchive(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "source.ipa")
	dstPath := filepath.Join(dir, "patched.ipa")

	infoPlist, err := plist.Marshal(map[string]any{
		"CFBundleIdentifier":         "com.example.beta",
		"CFBundleShortVersionString": "1.2.3",
		"CFBundleExecutable":         "Example",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	manifestPlist, err := plist.Marshal(map[string]any{
		"SinfPaths": []string{"SC_Info/Example.sinf"},
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	binaryData := bytes.Repeat([]byte("example-binary-payload-"), 64)
	sinfData := []byte("fake-sinf-bytes")

	raw := buildAppleLZFSEZIP(t, map[string][]byte{
		"Payload/Example.app/Info.plist":             infoPlist,
		"Payload/Example.app/SC_Info/Manifest.plist": manifestPlist,
		"Payload/Example.app/Example":                binaryData,
	})

	if err := os.WriteFile(srcPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	store := &appstore{os: operatingsystem.New()}
	item := downloadItemResult{
		Metadata: map[string]any{
			"bundleIdentifier":         "com.example.beta",
			"bundleShortVersionString": "1.2.3",
		},
		Sinfs: []Sinf{{ID: 1, Data: sinfData}},
	}
	acc := Account{Email: "tester@example.com"}

	if err := store.applyPatchesWithSinfs(item, acc, srcPath, dstPath, nil, true); err != nil {
		t.Fatalf("applyPatchesWithSinfs() failed: %v", err)
	}

	zr, err := zip.OpenReader(dstPath)
	if err != nil {
		t.Fatalf("open patched IPA: %v", err)
	}
	defer zr.Close()

	got := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		if f.Method == appleLZFSEMethod {
			t.Fatalf("entry %q still uses method 99", f.Name)
		}

		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %q: %v", f.Name, err)
		}

		data, err := io.ReadAll(rc)
		_ = rc.Close()

		if err != nil {
			t.Fatalf("read entry %q: %v", f.Name, err)
		}

		got[f.Name] = data
	}

	if !bytes.Equal(got["Payload/Example.app/Example"], binaryData) {
		t.Fatal("binary payload mismatch after rewrite")
	}

	if !bytes.Equal(got["Payload/Example.app/SC_Info/Example.sinf"], sinfData) {
		t.Fatal("sinf payload mismatch after rewrite")
	}

	var meta map[string]any
	if _, err := plist.Unmarshal(got["iTunesMetadata.plist"], &meta); err != nil {
		t.Fatalf("decode iTunesMetadata.plist: %v", err)
	}

	if meta["apple-id"] != "tester@example.com" {
		t.Fatalf("apple-id = %v, want tester@example.com", meta["apple-id"])
	}
}
