package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

// writeFixture keeps just enough state to check that the installed consumer
// makes the same valid upload, input, and CAS requests as the Service journey.
type writeFixture struct {
	fileKey string
	asset   a13n.Asset
	memory  a13n.Memory
	file    a13n.MemoryFile
}

func (f *writeFixture) serve(w http.ResponseWriter, r *http.Request, write func(int, any)) bool {
	failure := func(status int, code string, details map[string]string) {
		write(status, map[string]any{"error": map[string]any{"code": code, "details": details}})
	}
	invalid := func() { failure(400, "invalid_argument", nil) }
	notFound := func() { failure(404, "not_found", nil) }
	tagged := func(status int, value interface{ ETag() string }) {
		w.Header().Set("ETag", value.ETag())
		write(status, value)
	}
	cas := func(etag string) bool {
		switch r.Header.Get("If-Match") {
		case etag:
			return true
		case "":
			failure(428, "precondition_required", nil)
		default:
			failure(412, "precondition_failed", map[string]string{"current_etag": etag})
		}
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch {
	case path == "/uploads" && r.Method == "POST":
		key := r.Header.Get("Idempotency-Key")
		body, err := r.MultipartReader()
		if err != nil || !strings.HasSuffix(key, ":upload") || (f.fileKey != "" && f.fileKey != key) {
			invalid()
			break
		}
		part, err := body.NextPart()
		if err != nil || part.FormName() != "file" || part.FileName() != assetName || part.Header.Get("Content-Type") != "text/plain" {
			invalid()
			break
		}
		content, err := io.ReadAll(part)
		if err != nil || string(content) != assetText {
			invalid()
			break
		}
		f.fileKey = key
		write(200, a13n.Upload{UploadID: "upl", Filename: assetName, ContentType: "text/plain", Size: len(content)})
	case path == "/assets" && r.Method == "POST":
		var body a13n.AssetCreate
		if json.NewDecoder(r.Body).Decode(&body) != nil || f.fileKey == "" || body.UploadID != "upl" || body.Name != assetName || r.Header.Get("Idempotency-Key") != "" {
			invalid()
			break
		}
		status := 200
		if f.asset.ID == "" {
			f.asset = a13n.Asset{ID: "ast", Name: assetName, ContentType: "text/plain", Size: len(assetText), Version: 1}
			status = 201
		}
		tagged(status, f.asset)
	case path == "/assets/ast/content" && r.Method == "GET":
		if f.asset.ID == "" {
			notFound()
			break
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, assetText)
	case path == "/memories" && r.Method == "POST":
		var body a13n.MemoryCreate
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Name == "" {
			invalid()
			break
		}
		f.memory = a13n.Memory{ID: "mem", Name: body.Name, Version: 1}
		tagged(201, f.memory)
	case path == "/memories/mem":
		if f.memory.ID == "" {
			notFound()
			break
		}
		switch r.Method {
		case "GET":
			tagged(200, f.memory)
		case "PATCH":
			if !cas(f.memory.ETag()) {
				break
			}
			var body a13n.MemoryUpdate
			err := json.NewDecoder(r.Body).Decode(&body)
			name, ok := body.Name.Get()
			if err != nil || !ok {
				invalid()
				break
			}
			f.memory.Name = name
			f.memory.Version++
			tagged(200, f.memory)
		case "DELETE":
			if cas(f.memory.ETag()) {
				f.memory = a13n.Memory{}
				w.WriteHeader(204)
			}
		default:
			return false
		}
	case path == "/memories/mem/files" && r.Method == "POST":
		var body a13n.MemoryFileCreate
		if f.memory.ID == "" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Path == "" {
			invalid()
			break
		}
		f.file = a13n.MemoryFile{ID: "file", Path: body.Path, Content: body.Content, Version: 1}
		tagged(201, f.file)
	case f.file.Path != "" && path == "/memories/mem/files/"+f.file.Path:
		if f.file.ID == "" || f.memory.ID == "" {
			notFound()
			break
		}
		switch r.Method {
		case "GET":
			tagged(200, f.file)
		case "PUT":
			if !cas(f.file.ETag()) {
				break
			}
			var body a13n.MemoryFileReplace
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				invalid()
				break
			}
			f.file.Content = body.Content
			f.file.Version++
			tagged(200, f.file)
		case "DELETE":
			if cas(f.file.ETag()) {
				f.file.ID = ""
				w.WriteHeader(204)
			}
		default:
			return false
		}
	default:
		return false
	}
	return true
}
