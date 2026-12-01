package a13n

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/converge-ai-labs/a13n-sdk-go/internal/wire"
)

const pollInterval = 200 * time.Millisecond

// RunOption selects the target and request options for Run, Stream, or Submit.
type RunOption interface{ applyRun(*runConfig) }

type runConfig struct {
	threadID, forkID string
	delivery         *Delivery
	revision         Opt[string]
	options          *RunOptions
	setup            *NewThread
	request          []RequestOption
}

type runOption func(*runConfig)

func (o runOption) applyRun(c *runConfig)     { o(c) }
func (o RequestOption) applyRun(c *runConfig) { c.request = append(c.request, o) }

func WithThread(id string) RunOption    { return runOption(func(c *runConfig) { c.threadID = id }) }
func WithFork(id string) RunOption      { return runOption(func(c *runConfig) { c.forkID = id }) }
func WithDelivery(d Delivery) RunOption { return runOption(func(c *runConfig) { c.delivery = &d }) }
func WithAgentRevision(id string) RunOption {
	return runOption(func(c *runConfig) { c.revision = String(id) })
}
func WithRunOptions(options RunOptions) RunOption {
	return runOption(func(c *runConfig) { c.options = &options })
}

// WithNewThread supplies initial mounts, history, or session settings for a new
// thread. Agent and payload always come from the handle and input arguments.
func WithNewThread(setup NewThread) RunOption {
	return runOption(func(c *runConfig) { c.setup = &setup })
}

// Submit durably submits a message and returns its recoverable inbox handle.
func (a AgentHandle) Submit(ctx context.Context, input Input, opts ...RunOption) (*InboxEntryHandle, error) {
	var c runConfig
	for _, opt := range opts {
		opt.applyRun(&c)
	}
	if (c.threadID != "" && c.forkID != "") || (c.setup != nil && (c.threadID != "" || c.forkID != "")) {
		return nil, errors.New("a13n: choose a new thread, WithThread, or WithFork")
	}
	payload, err := input.payload()
	if err != nil {
		return nil, err
	}
	switch {
	case c.threadID != "":
		return a.client.Threads.Handle(c.threadID).Inbox.Create(ctx, Message{AgentID: a.agent_id, AgentRevisionID: c.revision, Delivery: c.delivery, Options: c.options, Input: payload}, c.request...)
	case c.forkID != "":
		return a.client.Runs.Handle(c.forkID).Fork(ctx, Fork{AgentID: a.agent_id, AgentRevisionID: c.revision, Delivery: c.delivery, Options: c.options, Input: payload}, c.request...)
	default:
		var body NewThread
		if c.setup != nil {
			body = *c.setup
		}
		body.AgentID, body.Input = a.agent_id, payload
		if c.delivery != nil {
			body.Delivery = c.delivery
		}
		if c.options != nil {
			body.Options = c.options
		}
		if c.revision.IsSet() {
			body.AgentRevisionID = c.revision
		}
		return a.client.Threads.Create(ctx, body, c.request...)
	}
}

// Run submits input and returns the sealed Run, including failed, waiting, or
// cancelled Runs. SDK and Service HTTP errors are returned separately.
func (a AgentHandle) Run(ctx context.Context, input Input, opts ...RunOption) (*Run, error) {
	entry, err := a.Submit(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return entry.Wait(ctx)
}

func bindSubmission(ctx context.Context, c *Client, op operation, req *http.Request, err error, match string, opts []RequestOption) (*InboxEntryHandle, error) {
	// Capture the logical submission key even on a normal acceptance.
	cfg, err := submissionOptions(op, err, match, opts)
	if err != nil {
		return nil, err
	}
	opts = appendRequestOption(opts, WithIdempotencyKey(cfg.idempotencyKey))
	receipt, err := doJSON[wire.SubmissionReceipt](ctx, c, op, req, nil, match, opts)
	if err != nil {
		return nil, err
	}
	if receipt == nil || receipt.Thread.ID == "" || receipt.Entry.ID == "" {
		return nil, &UnknownOutcomeError{Operation: op.name, IdempotencyKey: cfg.idempotencyKey, Cause: ErrProtocol}
	}
	entry := c.Threads.Handle(receipt.Thread.ID).Inbox.Handle(receipt.Entry.ID)
	entry.idempotencyKey = cfg.idempotencyKey
	return &entry, nil
}

func submissionOptions(op operation, buildErr error, match string, opts []RequestOption) (requestConfig, error) {
	cfg, err := configuration(op, match, opts)
	if err == nil && buildErr != nil {
		return cfg, errors.New("a13n: could not encode request for " + op.name)
	}
	return cfg, err
}

func submissionEntry(ctx context.Context, c *Client, op operation, req *http.Request, err error, match string, opts []RequestOption) (*InboxEntry, error) {
	receipt, err := doJSON[wire.SubmissionReceipt](ctx, c, op, req, err, match, opts)
	if err != nil {
		return nil, err
	}
	if receipt == nil {
		return nil, ErrProtocol
	}
	return &receipt.Entry, nil
}

func appendRequestOption(opts []RequestOption, extra RequestOption) []RequestOption {
	return append(append([]RequestOption(nil), opts...), extra)
}

func (e InboxEntryHandle) ID() string       { return e.entry_id }
func (e InboxEntryHandle) ThreadID() string { return e.thread_id }

// IdempotencyKey returns the original key if this handle was locally submitted.
func (e InboxEntryHandle) IdempotencyKey() string { return e.idempotencyKey }
func (r RunHandle) ID() string                    { return r.run_id }

// Wait binds to a Run once the entry is consumed, then waits for its outcome.
// A blocked entry returns InboxEntryError without waiting for the blocking Run.
func (e InboxEntryHandle) Wait(ctx context.Context) (*Run, error) {
	r, err := e.consumedRun(ctx)
	if err != nil {
		return nil, err
	}
	return r.Result(ctx)
}

func (e InboxEntryHandle) consumedRun(ctx context.Context) (RunHandle, error) {
	for {
		entry, err := e.Get(ctx, nil)
		if err != nil {
			return RunHandle{}, err
		}
		if entry == nil {
			return RunHandle{}, ErrProtocol
		}
		if blocked, _ := entry.BlockedByRunID.Get(); blocked != "" {
			return RunHandle{}, &InboxEntryError{Entry: entry}
		}
		id, _ := entry.AssignedRunID.Get()
		switch entry.Status {
		case "consumed":
			if id == "" {
				return RunHandle{}, ErrProtocol
			}
			return e.client.Runs.Handle(id), nil
		case "withdrawn", "failed":
			var run *Run
			if id != "" {
				run, _ = e.client.Runs.Handle(id).Get(ctx, nil, noRetry())
			}
			return RunHandle{}, &InboxEntryError{Entry: entry, Run: run}
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return RunHandle{}, err
		}
	}
}

func terminal(run *Run) bool {
	switch run.Status {
	case "completed", "waiting", "failed", "cancelled":
		return true
	}
	return false
}

// Result waits for the exact Run to seal using the caller's context.
func (r RunHandle) Result(ctx context.Context, opts ...RequestOption) (*Run, error) {
	for {
		run, err := r.Get(ctx, nil, opts...)
		if err != nil {
			return nil, err
		}
		if run == nil {
			return nil, ErrProtocol
		}
		if terminal(run) {
			return run, nil
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return nil, err
		}
	}
}

// Chat binds an Agent to a thread. An empty thread ID starts a new thread on
// the first call. A Chat is intended for sequential turns.
type Chat struct {
	agent    AgentHandle
	threadID string
}

func (a AgentHandle) Chat(threadID string) *Chat { return &Chat{agent: a, threadID: threadID} }
func (c *Chat) ThreadID() string                 { return c.threadID }

func (c *Chat) Submit(ctx context.Context, input Input, opts ...RunOption) (*InboxEntryHandle, error) {
	if c.threadID != "" {
		opts = append(append([]RunOption(nil), opts...), WithThread(c.threadID))
	}
	entry, err := c.agent.Submit(ctx, input, opts...)
	if err == nil {
		c.threadID = entry.ThreadID()
	}
	return entry, err
}
func (c *Chat) Run(ctx context.Context, input Input, opts ...RunOption) (*Run, error) {
	entry, err := c.Submit(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return entry.Wait(ctx)
}
