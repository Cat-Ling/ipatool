package appstore

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"

	"github.com/go-compressions/lzfse"
)

const appleLZFSEMethod = 99

func registerAppleZIPDecompressor(reader *zip.Reader) {
	reader.RegisterDecompressor(appleLZFSEMethod, func(source io.Reader) io.ReadCloser {
		return &appleLZFSEReader{source: source}
	})
}

type appleLZFSEReader struct {
	source io.Reader
	reader *bytes.Reader
	err    error
}

func (r *appleLZFSEReader) Read(p []byte) (int, error) {
	if r.reader == nil && r.err == nil {
		var compressed []byte

		compressed, r.err = io.ReadAll(r.source)
		if r.err == nil {
			var uncompressed []byte

			uncompressed, r.err = lzfse.Decompress(compressed)
			r.reader = bytes.NewReader(uncompressed)
		}
	}

	if r.err != nil {
		return 0, r.err
	}

	return r.reader.Read(p)
}

func (r *appleLZFSEReader) Close() error {
	return nil
}

// replicateAppleZIP rewrites Apple's method-99 archives instead of copying
// their private local-header layout. All members are CRC-checked by archive/zip
// and emitted using standard Store or Deflate compression.
func replicateAppleZIP(src *zip.ReadCloser, dst *zip.Writer) error {
	for _, file := range src.File {
		r, err := file.Open()
		if err != nil {
			return err
		}

		header := file.FileHeader
		header.Extra = zipExtraWithoutZIP64(header.Extra)

		if strings.HasSuffix(header.Name, "/") {
			header.Method = zip.Store
		} else {
			header.Method = zip.Deflate
		}

		w, err := dst.CreateHeader(&header)
		if err != nil {
			_ = r.Close()

			return err
		}

		_, copyErr := io.Copy(w, r)
		closeErr := r.Close()

		if copyErr != nil {
			return copyErr
		}

		if closeErr != nil {
			return closeErr
		}
	}

	return nil
}
