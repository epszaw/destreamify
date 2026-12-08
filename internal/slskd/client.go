// Package slskd is a minimal client for the slskd REST API (v0).
package slskd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client talks to a running slskd instance.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client

	// slskd allows only one concurrent enqueue request and answers 429 otherwise.
	enqueueMu sync.Mutex
}

// New creates a client. baseURL is the slskd root, e.g. http://localhost:5030.
func New(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/") + "/api/v0",
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 60 * time.Second},
	}
}

// APIError is returned for non-2xx responses.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := strings.TrimSpace(e.Body)
	if body == "" {
		return fmt.Sprintf("slskd %s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("slskd %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, body)
}

func statusIs(err error, code int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == code
}

// IsNotFound reports whether err is an HTTP 404 from slskd.
func IsNotFound(err error) bool { return statusIs(err, http.StatusNotFound) }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		req.Header.Set("X-API-Key", c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: string(b)}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ServerState is the Soulseek server connection state as seen by slskd.
type ServerState struct {
	Address     string `json:"address"`
	State       string `json:"state"`
	IsConnected bool   `json:"isConnected"`
	IsLoggedIn  bool   `json:"isLoggedIn"`
}

// Server returns the current Soulseek server connection state.
func (c *Client) Server(ctx context.Context) (ServerState, error) {
	var s ServerState
	err := c.do(ctx, http.MethodGet, "/server", nil, &s)
	return s, err
}

// ---------------------------------------------------------------- searches

// File is a single file in a search response.
type File struct {
	Filename          string `json:"filename"`
	Size              int64  `json:"size"`
	BitRate           int    `json:"bitRate"`
	BitDepth          int    `json:"bitDepth"`
	SampleRate        int    `json:"sampleRate"`
	Length            int    `json:"length"` // seconds
	Extension         string `json:"extension"`
	IsVariableBitRate bool   `json:"isVariableBitRate"`
}

// SearchResponse is the set of files one peer returned for a search.
type SearchResponse struct {
	Username          string `json:"username"`
	FileCount         int    `json:"fileCount"`
	Files             []File `json:"files"`
	HasFreeUploadSlot bool   `json:"hasFreeUploadSlot"`
	QueueLength       int64  `json:"queueLength"`
	UploadSpeed       int64  `json:"uploadSpeed"`
}

type searchRequest struct {
	ID                       string `json:"id"`
	SearchText               string `json:"searchText"`
	SearchTimeout            int    `json:"searchTimeout,omitempty"`
	ResponseLimit            int    `json:"responseLimit,omitempty"`
	FileLimit                int    `json:"fileLimit,omitempty"`
	FilterResponses          bool   `json:"filterResponses"`
	MinimumResponseFileCount int    `json:"minimumResponseFileCount,omitempty"`
	MaximumPeerQueueLength   int    `json:"maximumPeerQueueLength,omitempty"`
}

type search struct {
	ID            string           `json:"id"`
	State         string           `json:"state"`
	IsComplete    bool             `json:"isComplete"`
	ResponseCount int              `json:"responseCount"`
	Responses     []SearchResponse `json:"responses"`
}

// SearchOptions tunes a single search.
type SearchOptions struct {
	Timeout         time.Duration // how long peers may answer
	ResponseLimit   int
	FileLimit       int
	MaxPeerQueueLen int
	PollInterval    time.Duration
}

func (o *SearchOptions) defaults() {
	if o.Timeout <= 0 {
		o.Timeout = 12 * time.Second
	}
	if o.ResponseLimit <= 0 {
		o.ResponseLimit = 100
	}
	if o.FileLimit <= 0 {
		o.FileLimit = 10000
	}
	if o.MaxPeerQueueLen <= 0 {
		o.MaxPeerQueueLen = 100
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 750 * time.Millisecond
	}
}

// Search runs a search, waits for it to complete and returns all responses.
// The search is deleted from slskd afterwards.
func (c *Client) Search(ctx context.Context, text string, opts SearchOptions) ([]SearchResponse, error) {
	opts.defaults()
	id := newUUID()
	req := searchRequest{
		ID:                       id,
		SearchText:               text,
		SearchTimeout:            int(opts.Timeout / time.Millisecond),
		ResponseLimit:            opts.ResponseLimit,
		FileLimit:                opts.FileLimit,
		FilterResponses:          true,
		MinimumResponseFileCount: 1,
		MaximumPeerQueueLength:   opts.MaxPeerQueueLen,
	}
	if err := c.do(ctx, http.MethodPost, "/searches", req, nil); err != nil {
		return nil, err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.do(dctx, http.MethodDelete, "/searches/"+id, nil, nil)
	}()

	deadline := time.Now().Add(opts.Timeout + 20*time.Second)
	for {
		var s search
		if err := c.do(ctx, http.MethodGet, "/searches/"+id, nil, &s); err != nil {
			return nil, err
		}
		if s.IsComplete || strings.HasPrefix(s.State, "Completed") || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(opts.PollInterval):
		}
	}

	var responses []SearchResponse
	err := c.do(ctx, http.MethodGet, "/searches/"+id+"/responses", nil, &responses)
	if IsNotFound(err) {
		// Older slskd versions: responses are embedded in the search itself.
		var s search
		if err := c.do(ctx, http.MethodGet, "/searches/"+id+"?includeResponses=true", nil, &s); err != nil {
			return nil, err
		}
		return s.Responses, nil
	}
	return responses, err
}

// --------------------------------------------------------------- transfers

// Transfer is a download tracked by slskd.
type Transfer struct {
	ID               string  `json:"id"`
	Username         string  `json:"username"`
	Filename         string  `json:"filename"`
	Size             int64   `json:"size"`
	State            string  `json:"state"`
	BytesTransferred int64   `json:"bytesTransferred"`
	PercentComplete  float64 `json:"percentComplete"`
	PlaceInQueue     int     `json:"placeInQueue"`
	Exception        string  `json:"exception"`
}

// Transfer state helpers. slskd serializes flags as e.g. "Completed, Succeeded".
func (t Transfer) Succeeded() bool  { return strings.Contains(t.State, "Succeeded") }
func (t Transfer) Completed() bool  { return strings.HasPrefix(t.State, "Completed") }
func (t Transfer) InProgress() bool { return strings.Contains(t.State, "InProgress") }

type userTransfers struct {
	Username    string `json:"username"`
	Directories []struct {
		Directory string     `json:"directory"`
		Files     []Transfer `json:"files"`
	} `json:"directories"`
}

// UserDownloads lists all downloads from the given peer.
func (c *Client) UserDownloads(ctx context.Context, username string) ([]Transfer, error) {
	var ut userTransfers
	err := c.do(ctx, http.MethodGet, "/transfers/downloads/"+url.PathEscape(username), nil, &ut)
	if IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Transfer
	for _, d := range ut.Directories {
		out = append(out, d.Files...)
	}
	return out, nil
}

// EnqueueFile identifies a remote file to download.
type EnqueueFile struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

type enqueueResponse struct {
	Enqueued []json.RawMessage `json:"enqueued"`
	Failed   []json.RawMessage `json:"failed"`
}

// Enqueue asks slskd to download a file from a peer.
func (c *Client) Enqueue(ctx context.Context, username string, f EnqueueFile) error {
	return c.EnqueueFiles(ctx, username, []EnqueueFile{f})
}

// EnqueueFiles asks slskd to download several files from a peer in one
// request, so they queue at the peer together.
func (c *Client) EnqueueFiles(ctx context.Context, username string, files []EnqueueFile) error {
	if len(files) == 0 {
		return nil
	}
	c.enqueueMu.Lock()
	defer c.enqueueMu.Unlock()

	path := "/transfers/downloads/" + url.PathEscape(username)
	for attempt := 0; ; attempt++ {
		var resp enqueueResponse
		err := c.do(ctx, http.MethodPost, path, files, &resp)
		if statusIs(err, http.StatusTooManyRequests) && attempt < 10 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return err
		}
		if len(resp.Failed) > 0 && len(resp.Enqueued) == 0 {
			what := fmt.Sprintf("%q", files[0].Filename)
			if len(files) > 1 {
				what = fmt.Sprintf("%d files", len(files))
			}
			return fmt.Errorf("slskd refused to enqueue %s from %s: %s", what, username, string(resp.Failed[0]))
		}
		return nil
	}
}

// CancelDownload cancels a download; with remove it is also dropped from the list
// (slskd only removes completed transfers).
func (c *Client) CancelDownload(ctx context.Context, username, id string, remove bool) error {
	path := "/transfers/downloads/" + url.PathEscape(username) + "/" + url.PathEscape(id)
	if remove {
		path += "?remove=true"
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// DownloadsRootFiles lists the file names slskd sees at the top level of its
// downloads directory.
func (c *Client) DownloadsRootFiles(ctx context.Context) ([]string, error) {
	var dir struct {
		Files []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	if err := c.do(ctx, http.MethodGet, "/files/downloads/directories", nil, &dir); err != nil {
		return nil, err
	}
	names := make([]string, len(dir.Files))
	for i, f := range dir.Files {
		names[i] = f.Name
	}
	return names, nil
}
