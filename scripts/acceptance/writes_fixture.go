package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

// writeFixture keeps just enough state to check that the installed consumer
// makes the same valid upload, input, and CAS requests as the Service journey.
type writeFixture struct {
	fileKey    string
	asset      a13n.Asset
	memory     a13n.Memory
	file       a13n.MemoryFile
	schedule   a13n.Schedule
	connection a13n.Connection
}

func (f *writeFixture) serve(w http.ResponseWriter, r *http.Request, write func(int, any)) bool {
	failure := func(status int, code string, details any) {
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
		status := 200
		if f.fileKey == "" {
			status = 201
		}
		f.fileKey = key
		write(status, a13n.Upload{UploadID: "upl", Filename: assetName, ContentType: "text/plain", Size: len(content)})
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
	case path == "/assets/ast/retire" && r.Method == "POST":
		if cas(f.asset.ETag()) {
			f.asset.RetiredAt = a13n.Some(time.Now())
			f.asset.Version++
			tagged(200, f.asset)
		}
	case path == "/schedules" && r.Method == "POST":
		var body a13n.ScheduleCreate
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.State == nil || *body.State != a13n.ScheduleCreateStatePaused || body.Invocation.AgentID != "agent" {
			invalid()
			break
		}
		rule, err := body.Schedule.AsOnceSchedule()
		if err != nil || rule.Type != a13n.OnceScheduleTypeOnce || !rule.RunAt.After(time.Now()) {
			invalid()
			break
		}
		if body.Invocation.Options == nil {
			invalid()
			break
		}
		environment, ok := body.Invocation.Options.Environment.Get()
		if _, err := environment.ValueByDiscriminator(); !ok || err != nil {
			invalid()
			break
		}
		f.schedule = a13n.Schedule{ID: "schedule", Name: body.Name, State: a13n.ScheduleStatePaused, Version: 1, Invocation: body.Invocation}
		tagged(201, f.schedule)
	case path == "/schedules/schedule/archive" && r.Method == "POST":
		if cas(f.schedule.ETag()) {
			f.schedule.State = a13n.ScheduleStateArchived
			f.schedule.Version++
			tagged(200, f.schedule)
		}
	case path == "/schedules/schedule" && r.Method == "GET":
		tagged(200, f.schedule)
	case path == "/connections" && r.Method == "POST":
		var body a13n.ConnectionCreate
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Type != "mcp" || body.Name == "" || body.Auth == nil || *body.Auth != a13n.ConnectionAuthNone {
			invalid()
			break
		}
		config, err := body.Config.AsMCPConfig()
		if err != nil || config.URL != archiveConnectionURL {
			invalid()
			break
		}
		f.connection = a13n.Connection{ID: "conn", Type: body.Type, Name: body.Name, Auth: *body.Auth, Config: body.Config, Version: 1}
		tagged(201, f.connection)
	case path == "/connections/conn" && r.Method == "PATCH":
		if f.connection.ID == "" {
			notFound()
			break
		}
		if cas(f.connection.ETag()) {
			var body a13n.ConnectionUpdate
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Archived == nil || !*body.Archived {
				invalid()
				break
			}
			f.connection.Archived = *body.Archived
			f.connection.Version++
			tagged(200, f.connection)
		}
	case path == "/connections" && r.Method == "GET":
		view := r.URL.Query().Get("archive_view")
		if view != "" && view != "archived" {
			invalid()
			break
		}
		items := []a13n.Connection{}
		if f.connection.ID != "" && f.connection.Archived == (view == "archived") {
			items = append(items, f.connection)
		}
		write(200, a13n.Page[a13n.Connection]{Items: items})
	case path == "/memories" && r.Method == "POST":
		var body a13n.MemoryCreate
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Name == "" {
			invalid()
			break
		}
		f.memory = a13n.Memory{ID: "mem", Name: body.Name, Description: body.Description, Version: 1}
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
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				invalid()
				break
			}
			if body.Name != nil {
				if *body.Name == "" {
					failure(400, "invalid_argument", map[string]any{"fields": []a13n.FieldIssue{{Field: "body.name", Reason: "string_too_short"}}})
					break
				}
				f.memory.Name = *body.Name
			}
			if body.Description.IsSet() {
				f.memory.Description = body.Description
			}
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
