package callapi

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sync"
	"sync/atomic"

	contract "github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func prepareBody(ctx context.Context, request *http.Request, config *contract.Config, values map[string]any,
	acquire func(context.Context, []string) ([]contract.UploadPart, error),
) (int64, error) {
	var raw []byte
	var err error
	switch config.Body.Type {
	case "NONE":
		return 0, nil
	case "JSON":
		raw, err = config.JSONBody(values)
		request.Header.Set("Content-Type", "application/json")
	case "FORM":
		raw = []byte(contract.EncodeRows(config.Body.Fields, values))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	case "MULTIPART":
		return multipartBody(ctx, request, config, values, acquire)
	}
	if err != nil || len(raw) > constants.CallAPIMaxTextBodyBytes {
		return 0, failure(constants.CommandInputUnsupported)
	}
	if len(raw) > 0 {
		request.Body = io.NopCloser(bytes.NewReader(raw))
		request.ContentLength = int64(len(raw))
	}
	return 0, nil
}

func multipartBody(ctx context.Context, request *http.Request, config *contract.Config, values map[string]any,
	acquire func(context.Context, []string) ([]contract.UploadPart, error),
) (int64, error) {
	ids := make([]string, 0)
	for _, row := range config.Body.Fields {
		if row.Type == "ARTIFACT" {
			ids = append(ids, values[row.InputKey].(string))
		}
	}
	var parts []contract.UploadPart
	if len(ids) > 0 {
		if acquire == nil {
			return 0, failure(constants.ArtifactUnavailable)
		}
		var err error
		parts, err = acquire(ctx, ids)
		if err != nil {
			return 0, err
		}
		if len(parts) != len(ids) {
			return 0, failure(constants.ArtifactUnavailable)
		}
	}
	buffer := &framingBuffer{}
	writer := multipart.NewWriter(buffer)
	body := &segmentedBody{}
	// Pins belong to the coordinator; preparation failure still closes every reader.
	for _, part := range parts {
		if part.Reader != nil {
			body.closers = append(body.closers, part.Reader)
		}
	}
	ready := false
	defer func() {
		if !ready {
			_ = body.Close()
		}
	}()
	var readers []io.Reader
	flush := func() {
		data := bytes.Clone(buffer.Bytes())
		buffer.Reset()
		readers = append(readers, bytes.NewReader(data))
	}
	index := 0
	var payload int64
	for _, row := range config.Body.Fields {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if row.Type == "TEXT" {
			if err := writer.WriteField(row.Name, contract.Text(values[row.InputKey])); err != nil {
				return 0, err
			}
			continue
		}
		part := parts[index]
		index++
		if part.ID != ids[index-1] || part.Reader == nil || part.ByteLength <= 0 ||
			part.MediaType != constants.ScreenshotMediaType || part.Filename != part.ID+".png" ||
			part.ByteLength > constants.CallAPIMaxArtifactBytes-payload {
			return 0, failure(constants.ArtifactUnavailable)
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": row.Name, "filename": part.Filename}))
		header.Set("Content-Type", part.MediaType)
		if _, err := writer.CreatePart(header); err != nil {
			return 0, err
		}
		flush()
		readers = append(readers, &exactReader{reader: part.Reader, remaining: part.ByteLength})
		payload += part.ByteLength
	}
	if err := writer.Close(); err != nil {
		return 0, err
	}
	flush()
	body.reader = io.MultiReader(readers...)
	request.Body = body
	request.ContentLength = int64(buffer.total) + payload
	request.Header.Set("Content-Type", writer.FormDataContentType())
	ready = true
	return payload, nil
}

// Cumulative framing remains bounded even when earlier segments have been flushed.
type framingBuffer struct {
	bytes.Buffer
	total int
}

func (b *framingBuffer) Write(p []byte) (int, error) {
	if len(p) > constants.CallAPIMaxTextBodyBytes-b.total {
		return 0, failure(constants.CommandInputUnsupported)
	}
	n, err := b.Buffer.Write(p)
	b.total += n
	return n, err
}

// multipart.Writer uses io.WriteString; avoid bypassing the cumulative bound.
func (b *framingBuffer) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

type exactReader struct {
	reader    io.Reader
	remaining int64
}

func (r *exactReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	if err == io.EOF && r.remaining > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

type segmentedBody struct {
	reader   io.Reader
	closers  []io.ReadCloser
	once     sync.Once
	closed   atomic.Bool
	closeErr error
}

func (b *segmentedBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return b.reader.Read(p)
}
func (b *segmentedBody) Close() error {
	b.once.Do(func() {
		b.closed.Store(true)
		for _, reader := range b.closers {
			if err := reader.Close(); err != nil && b.closeErr == nil {
				b.closeErr = err
			}
		}
	})
	return b.closeErr
}
