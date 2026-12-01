package a13n

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Answer is one blocking approval decision or client-tool result.
type Answer struct {
	kind    string
	value   any
	message string
}
type Answers map[string]Answer

func Approve() Answer              { return Answer{kind: "approve"} }
func Deny(reason string) Answer    { return Answer{kind: "deny", message: reason} }
func Returned(value any) Answer    { return Answer{kind: "returned", value: value} }
func Failed(message string) Answer { return Answer{kind: "failed", message: message} }

type ResumeOption interface{ applyResume(*resumeConfig) }
type resumeConfig struct {
	input   Input
	request []RequestOption
}
type resumeOption func(*resumeConfig)

func (o resumeOption) applyResume(c *resumeConfig)  { o(c) }
func (o RequestOption) applyResume(c *resumeConfig) { c.request = append(c.request, o) }

// WithResumeInput atomically adds user input to the complete answer batch.
func WithResumeInput(input Input) ResumeOption {
	return resumeOption(func(c *resumeConfig) { c.input = input })
}

// Resume submits all blocking answers atomically and binds the successor Run.
func (r RunHandle) Resume(ctx context.Context, answers Answers, opts ...ResumeOption) (*RunHandle, error) {
	var cfg resumeConfig
	for _, opt := range opts {
		opt.applyResume(&cfg)
	}
	body := Resume{Approvals: map[string]ApprovalDecision{}, Calls: map[string]CallResult{}}
	for _, id := range slices.Sorted(maps.Keys(answers)) {
		a := answers[id]
		switch a.kind {
		case "approve", "deny":
			var decision ApprovalDecision
			if a.kind == "approve" {
				if err := decision.FromApprove(ApprovalGrant{Action: "approve"}); err != nil {
					return nil, err
				}
			} else {
				deny := ApprovalDenial{Action: "deny"}
				if a.message != "" {
					deny.Reason = String(a.message)
				}
				if err := decision.FromDeny(deny); err != nil {
					return nil, err
				}
			}
			body.Approvals[id] = decision
		case "returned", "failed":
			var result CallResult
			if a.kind == "returned" {
				raw, err := json.Marshal(a.value)
				if err != nil {
					return nil, err
				}
				if err := result.FromReturned(ToolReturn{Status: "returned", Value: raw}); err != nil {
					return nil, err
				}
			} else {
				if err := result.FromFailed(ToolFailure{Status: "failed", Message: a.message}); err != nil {
					return nil, err
				}
			}
			body.Calls[id] = result
		default:
			return nil, fmt.Errorf("a13n: answer for %q needs Approve, Deny, Returned, or Failed", id)
		}
	}
	if cfg.input != nil {
		payload, err := cfg.input.payload()
		if err != nil {
			return nil, err
		}
		body.Input = Some(payload)
	}
	successor, err := r.resume(ctx, body, cfg.request...)
	if err != nil {
		return nil, err
	}
	if successor == nil || successor.ID == "" {
		return nil, ErrProtocol
	}
	handle := r.client.Runs.Handle(successor.ID)
	return &handle, nil
}

// ToolHandler runs a single explicitly registered client tool.
type ToolHandler func(context.Context, PendingCall) (any, error)

// ToolLoopOptions configures the opt-in blocking tool and approval loop.
type ToolLoopOptions struct {
	Tools      map[string]ToolHandler
	OnApproval func(context.Context, PendingCall) (Answer, error)
	MaxRounds  int
	OnStep     func(context.Context, *Run)
	RunOptions []RunOption
}

var ErrToolRounds = errors.New("a13n: tool loop exhausted MaxRounds; inspect the waiting Run before resuming")

// RunTools follows blocking resume successors. Without a handler for every
// pending call, it returns the waiting Run for the application to handle.
func (a AgentHandle) RunTools(ctx context.Context, input Input, options ToolLoopOptions) (*Run, error) {
	rounds := options.MaxRounds
	if rounds < 0 {
		return nil, errors.New("a13n: MaxRounds must be nonnegative")
	}
	if rounds == 0 {
		rounds = 10
	}
	run, err := a.Run(ctx, input, options.RunOptions...)
	if err != nil {
		return run, err
	}
	for round := 0; ; round++ {
		if options.OnStep != nil {
			options.OnStep(ctx, run)
		}
		if run.Status != "waiting" {
			return run, nil
		}
		union, ok := run.Pending.Get()
		if !ok {
			return run, nil
		}
		pending, err := union.AsPending()
		if err != nil || len(pending.Approvals)+len(pending.Calls) == 0 {
			return run, nil
		}
		if len(pending.Approvals) > 0 && options.OnApproval == nil {
			return run, nil
		}
		for _, call := range pending.Calls {
			if options.Tools[call.ToolName] == nil {
				return run, nil
			}
		}
		if round == rounds {
			return run, ErrToolRounds
		}
		answers := make(Answers, len(pending.Approvals)+len(pending.Calls))
		for _, call := range pending.Approvals {
			if err := ctx.Err(); err != nil {
				return run, err
			}
			answer, err := options.OnApproval(ctx, call)
			if err != nil {
				return run, err
			}
			if answer.kind != "approve" && answer.kind != "deny" {
				return run, errors.New("a13n: approval handler must return Approve or Deny")
			}
			answers[string(call.ToolCallID)] = answer
		}
		for _, call := range pending.Calls {
			if err := ctx.Err(); err != nil {
				return run, err
			}
			value, err := options.Tools[call.ToolName](ctx, call)
			if err != nil {
				answers[string(call.ToolCallID)] = Failed(err.Error())
			} else {
				answers[string(call.ToolCallID)] = Returned(value)
			}
		}
		successor, err := a.client.Runs.Handle(run.ID).Resume(ctx, answers)
		if err != nil {
			return run, err
		}
		next, err := successor.Result(ctx)
		if err != nil {
			return run, err
		}
		run = next
	}
}

// Succeed finishes a retained external tool execution with a JSON value.
func (r ToolExecutionHandle) Succeed(ctx context.Context, value any, opts ...RequestOption) (*ExecutionView, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var body ToolExecutionResponse
	if err := body.FromSuccessfulResponse(SuccessfulResponse{Status: "succeeded", Value: raw}); err != nil {
		return nil, err
	}
	return r.Respond(ctx, body, opts...)
}

// Fail finishes a retained external tool execution with an error message.
func (r ToolExecutionHandle) Fail(ctx context.Context, message string, opts ...RequestOption) (*ExecutionView, error) {
	var body ToolExecutionResponse
	if err := body.FromFailedResponse(FailedResponse{Status: "failed", Error: message}); err != nil {
		return nil, err
	}
	return r.Respond(ctx, body, opts...)
}

func (r MCPInputHandle) Accept(ctx context.Context, content map[string]any, opts ...RequestOption) error {
	var encoded map[string]JSONValue
	if content != nil {
		encoded = make(map[string]JSONValue, len(content))
		for key, value := range content {
			raw, err := json.Marshal(value)
			if err != nil {
				return err
			}
			encoded[key] = raw
		}
	}
	body := MCPInputResponse{Action: "accept"}
	if encoded != nil {
		body.Content = Some(encoded)
	}
	return r.Respond(ctx, body, opts...)
}
func (r MCPInputHandle) Decline(ctx context.Context, opts ...RequestOption) error {
	return r.Respond(ctx, MCPInputResponse{Action: "decline"}, opts...)
}
func (r MCPInputHandle) Cancel(ctx context.Context, opts ...RequestOption) error {
	return r.Respond(ctx, MCPInputResponse{Action: "cancel"}, opts...)
}
