package main

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// eventStream writes the records of a crawl's wait on stdout for --events:
// one JSON object a line, each with its type first. job.started comes as the
// wait begins, and job.progress after each read that finds the crawl
// running. The last is always a result, the job as --wait prints it, or an
// error, the --json error object, and nothing follows it. Its methods do
// nothing on a nil stream, which a command without --events has.
type eventStream struct {
	mu  sync.Mutex
	out io.Writer
	// person is set when a person reads stdout at a terminal, where each
	// record loses what could take the terminal over, as a page does.
	person bool
	ended  bool
}

func newEventStream(rt runtime) *eventStream {
	return &eventStream{out: rt.stdout, person: rt.exec.stdoutTTY && rt.exec.agent == ""}
}

// started says that the wait on job, whose status is status, began at at,
// and how to resume it.
func (s *eventStream) started(job, status string, at time.Time, resume string) {
	s.write(plainJSON(struct {
		Type   string `json:"type"`
		JobID  string `json:"jobId"`
		Status string `json:"status,omitempty"`
		At     string `json:"at"`
		Resume string `json:"resume"`
	}{"job.started", job, status, at.UTC().Format(time.RFC3339), resume}), false)
}

// progress says how many pages the crawl job has crawled and has queued,
// elapsed into the wait.
func (s *eventStream) progress(job string, processed, queued int64, elapsed time.Duration) {
	s.write(plainJSON(struct {
		Type           string `json:"type"`
		JobID          string `json:"jobId"`
		PagesProcessed int64  `json:"pagesProcessed"`
		PagesQueued    int64  `json:"pagesQueued"`
		ElapsedSeconds int64  `json:"elapsedSeconds"`
	}{"job.progress", job, processed, queued, int64(elapsed.Round(time.Second) / time.Second)}), false)
}

// result is the last record of a wait that went well: data, the job as
// --wait prints it.
func (s *eventStream) result(data []byte) {
	s.write(typed("result", data), true)
}

// failed is the last record of a wait that failed with err, or nothing when
// err is nil.
func (s *eventStream) failed(err error) {
	if err != nil {
		s.write(typed("error", plainJSON(asFailure(err).envelope())), true)
	}
}

// write writes record as a line, unless the last record is out; last says
// that this one is.
func (s *eventStream) write(record []byte, last bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = last
	if s.person {
		record = []byte(forTerminal(string(record)))
	}
	write(s.out, append(record, '\n'))
}

// plainJSON is value as JSON on one line, with <, > and & as they are.
func plainJSON(value any) []byte {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.Encode(value)
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
}

// typed is the JSON object raw on one line, with "type": kind first in place
// of any type it had.
func typed(kind string, raw []byte) []byte {
	record := bytes.NewBufferString(`{"type":`)
	record.Write(plainJSON(kind))
	fields, _ := members(bytes.TrimSpace(raw))
	for _, m := range fields {
		if m.key == "type" {
			continue
		}
		record.WriteByte(',')
		record.Write(plainJSON(m.key))
		record.WriteByte(':')
		// An answer laid out over lines would break the record over them.
		json.Compact(record, m.value)
	}
	record.WriteByte('}')
	return record.Bytes()
}
