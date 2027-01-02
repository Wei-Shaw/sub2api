// Package sessiontrace records opted-in, authenticated model traffic without
// coupling the gateway transports to an admin handler or a database write.
package sessiontrace

import (
	"net/http"
	"time"
)

// Identity contains no API key material and is copied before the request ends.
type Identity struct {
	Route                             string // Static gateway route pattern; never the raw URL or query.
	MetadataOnly                      bool
	UserID, KeyID, GroupID            int64
	User, KeyName, Session, RequestID string
}

// Routing is supplied by the gateway after the handler resolves the model.
type Routing struct {
	Model, UpstreamModel string
	AccountID            int64
}

type Message struct {
	Method    string      `json:"method,omitempty"`
	URL       string      `json:"url,omitempty"`
	Protocol  string      `json:"protocol,omitempty"`
	Status    int         `json:"status,omitempty"`
	Headers   http.Header `json:"headers"`
	Body      string      `json:"body,omitempty"`
	Size      int64       `json:"size"`
	Omitted   string      `json:"omitted,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	Unchanged bool        `json:"unchanged,omitempty"`
}

type Exchange struct {
	AccountID   int64   `json:"account_id"`
	Sent        Message `json:"sent"`
	Returned    Message `json:"returned"`
	FirstByteMS int64   `json:"first_byte_ms"`
	DurationMS  int64   `json:"duration_ms"`
	Failed      bool    `json:"failed,omitempty"`
}

type Packets struct {
	Received Message    `json:"received"`
	Attempts []Exchange `json:"attempts"`
}

type Tool struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Preview   string `json:"preview"`
	Arguments string `json:"arguments,omitempty"`
	Result    string `json:"result,omitempty"`
	ResultID  string `json:"result_id,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
}

type Reply struct {
	Text      string `json:"text"`
	Thinking  string `json:"thinking,omitempty"`
	Encrypted bool   `json:"encrypted,omitempty"`
	Tools     []Tool `json:"tools"`
	Stop      string `json:"stop,omitempty"`
	Events    int    `json:"events"`
	Model     string `json:"model,omitempty"`
	Input     int64  `json:"input"`
	Cached    int64  `json:"cached"`
	Output    int64  `json:"output"`
}

// Summary is bounded independently of the original payload. It is enough to
// build both the conversation and the four-level tree without fetching bodies.
type Summary struct {
	Route           string    `json:"route,omitempty"`
	ID              string    `json:"id"`
	RequestID       string    `json:"request_id,omitempty"`
	Session         string    `json:"session"`
	Label           string    `json:"label"`
	ClientSession   string    `json:"client_session"`
	UserID          int64     `json:"user_id"`
	User            string    `json:"user"`
	KeyID           int64     `json:"key_id"`
	KeyName         string    `json:"key_name"`
	GroupID         int64     `json:"group_id"`
	Client          string    `json:"client"`
	Agent           string    `json:"agent,omitempty"`
	Auxiliary       bool      `json:"auxiliary"`
	WebSocket       bool      `json:"websocket"`
	Started         time.Time `json:"started"`
	DurationMS      int64     `json:"duration_ms"`
	FirstByteMS     int64     `json:"first_byte_ms"`
	Live            bool      `json:"live"`
	Status          int       `json:"status"`
	Failed          bool      `json:"failed"`
	Attempts        int       `json:"attempts"`
	AccountID       int64     `json:"account_id"`
	Model           string    `json:"model"`
	UpstreamModel   string    `json:"upstream_model"`
	Prompt          string    `json:"prompt"`
	MessageCount    int       `json:"message_count"`
	Incremental     bool      `json:"incremental"`
	Answer          string    `json:"answer"`
	AnswerTruncated bool      `json:"answer_truncated,omitempty"`
	Tools           []Tool    `json:"tools"`
	Input           int64     `json:"input"`
	Cached          int64     `json:"cached"`
	Output          int64     `json:"output"`
	NoBody          bool      `json:"no_body"`
}

type Detail struct {
	Summary Summary  `json:"summary"`
	Packets *Packets `json:"packets,omitempty"`
	Replies []Reply  `json:"replies"`
}

type Session struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	UserID   int64     `json:"user_id"`
	User     string    `json:"user"`
	KeyName  string    `json:"key_name"`
	Client   string    `json:"client"`
	Latest   time.Time `json:"latest"`
	Prompt   string    `json:"prompt"`
	Turns    int       `json:"turns"`
	Requests int       `json:"requests"`
	Tools    int       `json:"tools"`
	Failures int       `json:"failures"`
	Live     bool      `json:"live"`
}
