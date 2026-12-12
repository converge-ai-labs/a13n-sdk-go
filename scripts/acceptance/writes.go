package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

const assetName = "acceptance.txt"
const assetText = "a13n Go SDK acceptance attachment\n"
const assetPrompt = "Read the attachment and say hello"

func verifyAssetUpload(ctx context.Context, client *a13n.Client, agent a13n.AgentHandle) {
	key := fmt.Sprintf("go-sdk-asset-%d", time.Now().UnixNano())
	var raw a13n.RawResponse
	upload := func() *a13n.Asset {
		return must(client.Assets.Upload(ctx, a13n.UploadFile{
			Filename: assetName,
			Body:     strings.NewReader(assetText),
		}, a13n.WithIdempotencyKey(key), a13n.WithResponseInto(&raw)))
	}
	asset := upload()
	mediaType, _, err := mime.ParseMediaType(asset.ContentType)
	check(err == nil && mediaType == "text/plain" && asset.Name == assetName && asset.Size == len(assetText) && asset.ID != "", "uploaded asset metadata mismatch")
	check(upload().ID == asset.ID && raw.StatusCode == 200, "asset upload did not replay to the same asset")
	handle := client.Assets.Handle(asset.ID)
	content := must(handle.Content.Get(ctx))
	got := must(io.ReadAll(content))
	check(content.Close() == nil && string(got) == assetText, "downloaded asset differs from uploaded bytes")
	run := must(agent.Run(ctx, a13n.Input{a13n.TextPart(assetPrompt), asset}))
	check(run.Status == "completed", "asset input Run did not complete")
	retired := must(handle.Retire(ctx, asset.ETag(), a13n.WithResponseInto(&raw)))
	_, isRetired := retired.RetiredAt.Get()
	check(isRetired && retired.ID == asset.ID && retired.ETag() != asset.ETag() && raw.StatusCode == 200 && raw.Headers.Get("ETag") == retired.ETag(), "asset retirement did not return the retired Asset and its new ETag")
	fmt.Println("asset upload, replay, content, input, and retirement passed")
}

func verifyMemories(ctx context.Context, client *a13n.Client) {
	var raw a13n.RawResponse
	capture := a13n.WithResponseInto(&raw)
	name := fmt.Sprintf("go-sdk-acceptance-%d", time.Now().UnixNano())
	const description = "A description that must survive omission"
	created := must(client.Memories.Create(ctx, a13n.MemoryCreate{Name: name, Description: a13n.Some(description)}, capture))
	check(created.Name == name && created.ID != "" && raw.Headers.Get("ETag") == created.ETag(), "incorrect Memory creation or ETag")
	memory := client.Memories.Handle(created.ID)
	read := must(memory.Get(ctx, capture))
	check(read.ID == created.ID && read.ETag() == created.ETag() && raw.Headers.Get("ETag") == read.ETag(), "Memory read did not match creation")
	updatedName := name + "-updated"
	updated := must(memory.Update(ctx, read.ETag(), a13n.MemoryUpdate{Name: &updatedName}, capture))
	check(updated.Name == name+"-updated" && updated.ETag() != read.ETag() && raw.Headers.Get("ETag") == updated.ETag(), "Memory update did not advance its ETag")
	staleName := name + "-stale"
	_, err := memory.Update(ctx, read.ETag(), a13n.MemoryUpdate{Name: &staleName})
	checkStaleETag(err, updated.ETag())
	preserved, present := must(memory.Get(ctx)).Description.Get()
	check(present && preserved == description, "omitted PATCH description was changed")
	cleared := must(memory.Update(ctx, updated.ETag(), a13n.MemoryUpdate{Description: a13n.Null[string]()}, capture))
	check(cleared.Description.IsNull() && cleared.Name == updatedName && cleared.ETag() != updated.ETag() && raw.Headers.Get("ETag") == cleared.ETag(), "explicit null did not clear description alone")
	check(must(memory.Get(ctx)).Description.IsNull(), "cleared description did not persist")

	invalidName := ""
	_, err = memory.Update(ctx, cleared.ETag(), a13n.MemoryUpdate{Name: &invalidName})
	var invalid *a13n.APIStatusError
	check(errors.Is(err, a13n.ErrBadRequest) && errors.As(err, &invalid) && invalid.Code == "invalid_argument", "invalid PATCH was not rejected as invalid_argument")
	issues := invalid.FieldIssues()
	check(len(issues) == 1 && issues[0].Field == "body.name" && issues[0].Reason != "", "invalid PATCH did not return the body.name field issue")
	check(must(memory.Get(ctx)).ETag() == cleared.ETag(), "validation failure changed the Memory")

	const path = "notes/acceptance.md"
	first := must(memory.Files.Create(ctx, a13n.MemoryFileCreate{Path: path, Content: "initial content\n"}, capture))
	check(first.Path == path && first.ID != "" && raw.Headers.Get("ETag") == first.ETag(), "file creation ETag must name the file, not its path")
	file := memory.Files.Handle(path)
	saved := must(file.Read(ctx, capture))
	check(saved.ID == first.ID && saved.Content == "initial content\n" && raw.Headers.Get("ETag") == first.ETag(), "wrong Memory file readback")
	changed := must(file.Replace(ctx, saved.ETag(), a13n.MemoryFileReplace{Content: "changed content\n"}, capture))
	check(changed.ID == first.ID && changed.Content == "changed content\n" && changed.ETag() != saved.ETag() && raw.Headers.Get("ETag") == changed.ETag(), "file replacement did not advance its ETag")
	checkStaleETag(file.Delete(ctx, saved.ETag()), changed.ETag())
	check(must(file.Read(ctx)).Content == changed.Content, "stale CAS changed the file")
	mustDelete(file.Delete(ctx, changed.ETag(), capture), raw.StatusCode)
	_, err = file.Read(ctx)
	check(errors.Is(err, a13n.ErrNotFound), "deleted file is still readable")

	current := must(memory.Get(ctx))
	check(current.Name == updated.Name, "stale CAS changed the Memory")
	mustDelete(memory.Delete(ctx, current.ETag(), capture), raw.StatusCode)
	_, err = memory.Get(ctx)
	check(errors.Is(err, a13n.ErrNotFound), "deleted Memory is still readable")
	fmt.Println("Memory CRUD, PATCH omission and null, field errors, and Memory file CAS passed")
}

func checkStaleETag(err error, want string) {
	var status *a13n.APIStatusError
	check(errors.Is(err, a13n.ErrPreconditionFailed) && errors.As(err, &status), "stale write did not fail its precondition")
	var got string
	check(json.Unmarshal(status.Details["current_etag"], &got) == nil && got == want, "stale write did not report the latest ETag")
}

func mustDelete(err error, status int) {
	if err != nil {
		panic(err)
	}
	check(status == 204, "delete did not return HTTP 204")
}
