package a13n

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
)

const realtimeProtocol = "a13n.realtime.v1"

// RealtimeSocket exchanges PCM16LE audio and typed JSON commands. One reader
// may receive frames while other goroutines send commands. Close releases the
// socket; Stop asks Service to end and seal the call.
type RealtimeSocket struct {
	conn *websocket.Conn
	run  RunHandle
}

// Connect redeems a single-use ticket with the Service on this client's origin.
func (r RealtimeResource) Connect(ctx context.Context, ticket *RealtimeSessionTicket) (*RealtimeSocket, error) {
	if ticket == nil || ticket.Ticket == "" || ticket.RunID == "" || string(ticket.Subprotocol) != realtimeProtocol {
		return nil, errors.New("a13n: a valid realtime session ticket is required")
	}
	base, _ := url.Parse(r.client.baseURL)
	path, err := url.Parse(ticket.WebsocketPath)
	if err != nil || path.IsAbs() || path.Host != "" || !strings.HasPrefix(path.Path, "/api/v1/") || path.RawQuery != "" || path.Fragment != "" || path.User != nil {
		return nil, errors.New("a13n: invalid realtime WebSocket path")
	}
	endpoint := base.ResolveReference(&url.URL{Path: "." + path.Path, RawPath: relativeRawPath(path.RawPath)})
	// The ticket is the only WebSocket credential. Retain transport and TLS
	// settings but do not send cookies or follow redirects.
	client := *r.client.http
	client.Jar = nil
	client.Timeout = 0
	client.CheckRedirect = refuseRedirect
	conn, res, err := websocket.Dial(ctx, endpoint.String(), &websocket.DialOptions{HTTPClient: &client, Subprotocols: []string{realtimeProtocol, ticket.Ticket}})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if res != nil && res.StatusCode != http.StatusSwitchingProtocols {
			var body []byte
			if res.Body != nil {
				body, _ = readResponse(res)
			}
			return nil, unsuccessful(res, body)
		}
		return nil, ErrTransport
	}
	if conn.Subprotocol() != realtimeProtocol {
		conn.CloseNow()
		return nil, ErrProtocol
	}
	return &RealtimeSocket{conn: conn, run: r.client.Runs.Handle(ticket.RunID)}, nil
}

func relativeRawPath(path string) string {
	if path == "" {
		return ""
	}
	return "." + path
}
func (s *RealtimeSocket) Close() error { return s.conn.CloseNow() }

// RealtimeFrame represents an audio frame or a JSON event. Raw keeps fields
// from newer Service versions. DesktopOverlay is set for desktop_overlay events.
type RealtimeFrame struct {
	Type                 RealtimeEventType `json:"type"`
	PCM16LE              []byte            `json:"-"`
	AcceptsText          bool              `json:"accepts_text"`
	SupportsInterruption bool              `json:"supports_interruption"`
	AudioInputHz         int               `json:"audio_input_hz"`
	AudioOutputHz        int               `json:"audio_output_hz"`
	// AudioHz is the PCM-ready alias for AudioOutputHz. Transport is set
	// by the WebRTC-ready variant and is empty for the PCM-ready variant.
	AudioHz        int                  `json:"audio_hz"`
	Transport      string               `json:"transport"`
	ThreadID       string               `json:"thread_id"`
	SessionID      string               `json:"session_id"`
	RunID          string               `json:"run_id"`
	Status         RunStatus            `json:"status"`
	Reason         string               `json:"reason"`
	Offset         int64                `json:"offset"`
	Code           string               `json:"code"`
	Message        string               `json:"message"`
	MessageID      string               `json:"message_id"`
	Role           string               `json:"role"`
	Text           string               `json:"text"`
	Final          bool                 `json:"final"`
	CallID         string               `json:"call_id"`
	Name           string               `json:"name"`
	Arguments      json.RawMessage      `json:"arguments"`
	Raw            json.RawMessage      `json:"-"`
	DesktopOverlay *DesktopOverlayFrame `json:"-"`
}

type RealtimeEventType string

const (
	RealtimeAudio            RealtimeEventType = "audio"
	RealtimeAccepted         RealtimeEventType = "accepted"
	RealtimeReady            RealtimeEventType = "ready"
	RealtimeTranscript       RealtimeEventType = "transcript"
	RealtimePlaybackPosition RealtimeEventType = "playback_position"
	RealtimeInterrupted      RealtimeEventType = "interrupted"
	RealtimeDesktopOverlay   RealtimeEventType = "desktop_overlay"
	RealtimeEnding           RealtimeEventType = "ending"
	RealtimeSealed           RealtimeEventType = "sealed"
	RealtimeError            RealtimeEventType = "error"
)

func (s *RealtimeSocket) Receive(ctx context.Context) (RealtimeFrame, error) {
	kind, raw, err := s.conn.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return RealtimeFrame{}, ctx.Err()
		}
		if closeStatus := websocket.CloseStatus(err); closeStatus == websocket.StatusNormalClosure || closeStatus == websocket.StatusGoingAway || errors.Is(err, io.EOF) {
			return RealtimeFrame{}, io.EOF
		}
		return RealtimeFrame{}, ErrTransport
	}
	if kind == websocket.MessageBinary {
		if len(raw)%2 != 0 {
			return RealtimeFrame{}, ErrProtocol
		}
		return RealtimeFrame{Type: RealtimeAudio, PCM16LE: raw}, nil
	}
	frame := RealtimeFrame{Raw: raw}
	if decodeJSON(raw, &frame) != nil || frame.Type == "" {
		return RealtimeFrame{}, ErrProtocol
	}
	if frame.Type == RealtimeDesktopOverlay {
		var payload struct {
			Snapshot *DesktopOverlaySnapshot `json:"snapshot"`
		}
		if decodeJSON(raw, &payload) != nil || payload.Snapshot == nil {
			return RealtimeFrame{}, ErrProtocol
		}
		frame.DesktopOverlay = &DesktopOverlayFrame{Type: DesktopOverlayFrameTypeDesktopOverlay, Snapshot: *payload.Snapshot}
	}
	if frame.Type == RealtimeSealed && frame.RunID != s.run.ID() {
		return RealtimeFrame{}, ErrProtocol
	}
	return frame, nil
}

func (s *RealtimeSocket) SendPCM(ctx context.Context, pcm16le []byte) error {
	if len(pcm16le)%2 != 0 {
		return errors.New("a13n: PCM16LE must contain complete samples")
	}
	return s.send(ctx, websocket.MessageBinary, pcm16le)
}
func (s *RealtimeSocket) send(ctx context.Context, kind websocket.MessageType, body []byte) error {
	if err := s.conn.Write(ctx, kind, body); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrTransport
	}
	return nil
}
func (s *RealtimeSocket) command(ctx context.Context, value any) error {
	bytes, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.send(ctx, websocket.MessageText, bytes)
}
func (s *RealtimeSocket) Input(ctx context.Context, text string, assetIDs ...string) error {
	return s.command(ctx, struct {
		Type     string   `json:"type"`
		Text     string   `json:"text"`
		AssetIDs []string `json:"asset_ids,omitempty"`
	}{"input", text, assetIDs})
}
func (s *RealtimeSocket) Interrupt(ctx context.Context, playedBytes int64) error {
	return s.command(ctx, struct {
		Type        string `json:"type"`
		PlayedBytes int64  `json:"played_bytes"`
	}{"interrupt", playedBytes})
}
func (s *RealtimeSocket) CommitAudio(ctx context.Context) error {
	return s.command(ctx, map[string]string{"type": "audio_commit"})
}
func (s *RealtimeSocket) Stop(ctx context.Context) error {
	return s.command(ctx, map[string]string{"type": "stop"})
}

// Result reads the exact Run over HTTP. Use it after receiving sealed or if the
// socket closed before that frame. The last frame is never the source of output.
func (s *RealtimeSocket) Result(ctx context.Context) (*Run, error) { return s.run.Result(ctx) }
