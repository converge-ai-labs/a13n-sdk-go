package a13n

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"path"
	"strings"
)

// UploadFile supplies a body, filename, and optional media type. Bytes readers
// and strings readers are replayable; other readers upload once.
type UploadFile struct {
	Filename    string
	ContentType string
	Body        io.Reader
}

var uploadTypes = map[string]string{
	".avif": "image/avif", ".csv": "text/csv", ".gif": "image/gif", ".html": "text/html", ".jpeg": "image/jpeg", ".jpg": "image/jpeg", ".json": "application/json", ".md": "text/markdown", ".mp3": "audio/mpeg", ".mp4": "video/mp4", ".pdf": "application/pdf", ".png": "image/png", ".svg": "image/svg+xml", ".txt": "text/plain", ".wav": "audio/wav", ".webp": "image/webp", ".zip": "application/zip",
}

func multipartBody(file UploadFile) (BinaryRequest, error) {
	if file.Body == nil || file.Filename == "" {
		return BinaryRequest{}, errors.New("a13n: upload needs a filename and body")
	}
	contentType := file.ContentType
	if contentType == "" {
		contentType = uploadTypes[strings.ToLower(path.Ext(file.Filename))]
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if _, _, err := mime.ParseMediaType(contentType); err != nil || strings.ContainsAny(file.Filename, "\r\n") {
		return BinaryRequest{}, errors.New("a13n: invalid upload filename or content type")
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": file.Filename}))
	h.Set("Content-Type", contentType)
	if _, err := writer.CreatePart(h); err != nil {
		return BinaryRequest{}, err
	}
	start := buf.Len()
	if err := writer.Close(); err != nil {
		return BinaryRequest{}, err
	}
	header, footer := buf.Bytes()[:start], buf.Bytes()[start:]
	switch body := file.Body.(type) {
	case *bytes.Reader:
		copy := *body
		multipart := bytes.NewBuffer(make([]byte, 0, len(header)+copy.Len()+len(footer)))
		multipart.Write(header)
		_, _ = copy.WriteTo(multipart)
		multipart.Write(footer)
		return BinaryRequest{ContentType: writer.FormDataContentType(), Body: multipart}, nil
	case *strings.Reader:
		copy := *body
		multipart := bytes.NewBuffer(make([]byte, 0, len(header)+copy.Len()+len(footer)))
		multipart.Write(header)
		_, _ = copy.WriteTo(multipart)
		multipart.Write(footer)
		return BinaryRequest{ContentType: writer.FormDataContentType(), Body: multipart}, nil
	default:
		return BinaryRequest{ContentType: writer.FormDataContentType(), Body: io.MultiReader(bytes.NewReader(header), file.Body, bytes.NewReader(footer))}, nil
	}
}

// AssetUploadError records the logical key and, if known, the completed upload.
// Pass IdempotencyKey back to Assets.Upload with the same file, or reconcile
// the Asset separately with UploadID and the same name.
type AssetUploadError struct {
	IdempotencyKey string
	UploadID       string
	Err            error
}

func (e *AssetUploadError) Unwrap() error { return e.Err }
func (e *AssetUploadError) Error() string {
	return fmt.Sprintf("a13n: asset creation from upload %s failed; reuse upload key %q: %v", e.UploadID, e.IdempotencyKey, e.Err)
}

// Upload transfers a file, then creates an Asset with the returned upload ID.
// Keep the same logical key, filename, and contents when reconciling a failure.
// Asset creation is idempotent in Service on (upload_id, name).
func (r AssetsResource) Upload(ctx context.Context, file UploadFile, opts ...RequestOption) (*Asset, error) {
	var cfg requestConfig
	for _, apply := range opts {
		apply(&cfg)
	}
	if cfg.idempotencyKey == "" {
		cfg.idempotencyKey = newKey()
	}
	if cfg.ifMatch != "" {
		return nil, errors.New("a13n: upload does not accept If-Match")
	}
	if cfg.deviceCredential != "" {
		return nil, errors.New("a13n: upload does not accept a device credential")
	}
	upload, err := r.Uploads.Create(ctx, file, WithIdempotencyKey(cfg.idempotencyKey+":upload"), WithResponseInto(cfg.raw))
	if err != nil {
		var unknown *UnknownOutcomeError
		if errors.As(err, &unknown) {
			copy := *unknown
			copy.Operation = "assets.upload"
			copy.IdempotencyKey = cfg.idempotencyKey
			return nil, &copy
		}
		return nil, err
	}
	if upload == nil || upload.UploadID == "" {
		return nil, &UnknownOutcomeError{Operation: "assets.upload", IdempotencyKey: cfg.idempotencyKey, Cause: ErrProtocol}
	}
	asset, err := r.Create(ctx, AssetCreate{UploadID: upload.UploadID, Name: file.Filename}, WithResponseInto(cfg.raw))
	if err != nil {
		var unknown *UnknownOutcomeError
		if errors.As(err, &unknown) {
			copy := *unknown
			copy.Operation = "assets.upload"
			copy.IdempotencyKey = cfg.idempotencyKey
			err = &copy
		}
		return nil, &AssetUploadError{IdempotencyKey: cfg.idempotencyKey, UploadID: upload.UploadID, Err: err}
	}
	return asset, nil
}
