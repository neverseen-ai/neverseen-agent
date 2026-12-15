package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// The failure these tests exist for cannot be reached by sending whole tokens:
// generated text arrives in pieces of a few characters, so a token the model
// echoed is regularly split across two events. A rehydrator that only ever sees
// one event at a time forwards "[EMA" and then "IL_1]" to the caller, and every
// test built on whole events passes while it does.

// rehydrate runs a stream through the rehydrator and returns what a caller would
// read.
func rehydrate(t *testing.T, stream string, known map[string]string) string {
	t.Helper()

	out, err := io.ReadAll(newStreamRehydrator(io.NopCloser(strings.NewReader(stream)), known, nil, nil))
	if err != nil {
		t.Fatalf("read the rehydrated stream: %v", err)
	}
	return string(out)
}

func TestStreamRehydratorReassemblesASplitToken(t *testing.T) {
	known := map[string]string{"[EMAIL_1]": "claire@example.fr"}

	tests := []struct {
		name   string
		pieces []string
	}{
		{
			name:   "whole in one delta",
			pieces: []string{"Write to [EMAIL_1] today"},
		},
		{
			// The realistic case, and the one a line-at-a-time expander cannot
			// do anything about.
			name:   "split down the middle",
			pieces: []string{"Write to [EMA", "IL_1] today"},
		},
		{
			name:   "split at the opening bracket",
			pieces: []string{"Write to ", "[EMAIL_1] today"},
		},
		{
			name:   "split before the closing bracket",
			pieces: []string{"Write to [EMAIL_1", "] today"},
		},
		{
			name:   "one character at a time",
			pieces: chars("Write to [EMAIL_1] today"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stream strings.Builder
			for _, piece := range tt.pieces {
				fmt.Fprintf(&stream, "event: content_block_delta\ndata: %s\n\n", anthropicDelta(piece))
			}
			stream.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

			got := rehydrate(t, stream.String(), known)

			// The caller concatenates the deltas, so that concatenation is what
			// has to carry the original — not any single event.
			if text := concatenatedText(t, got); text != "Write to claire@example.fr today" {
				t.Errorf("the caller would read %q, want %q", text, "Write to claire@example.fr today")
			}
			if strings.Contains(got, "[EMAIL_") {
				t.Errorf("a token fragment survived:\n%s", got)
			}
		})
	}
}

// The OpenAI-compatible shape, which the seven providers that are neither Anthropic
// nor Codex speak. A rehydrator that only knew one shape would silently do nothing for
// most of the catalogue of providers.
func TestStreamRehydratorHandlesTheOpenAIShape(t *testing.T) {
	known := map[string]string{"[NIR_1]": "184037511600176"}

	stream := "data: " + openAIDelta("Le NIR est [NIR") + "\n\n" +
		"data: " + openAIDelta("_1] au dossier") + "\n\n" +
		"data: [DONE]\n\n"

	got := rehydrate(t, stream, known)
	if !strings.Contains(got, "184037511600176") {
		t.Errorf("the value was not restored:\n%s", got)
	}
	if strings.Contains(got, "[NIR") {
		t.Errorf("a token fragment survived:\n%s", got)
	}
	// The terminator is not JSON and must reach the client untouched, or the
	// client waits forever for an end that never comes.
	if !strings.Contains(got, "data: [DONE]") {
		t.Errorf("the [DONE] sentinel was lost:\n%s", got)
	}
}

// A tail held back from the last piece of text has to go out before "[DONE]".
//
// The OpenAI family has no stop event and its deltas carry no block index, so
// nothing closed the block before the end of the stream: the tail was flushed
// after the sentinel, where every SDK has already stopped reading, and the
// characters the caller wrote were delivered to nobody.
func TestAnOpenAITailIsReleasedBeforeTheDoneSentinel(t *testing.T) {
	known := map[string]string{"[NIR_1]": "184037511600176"}

	stream := "data: " + openAIDelta("dossier [NIR") + "\n\n" +
		"data: " + `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"

	got := rehydrate(t, stream, known)

	done := strings.Index(got, "data: [DONE]")
	if done < 0 {
		t.Fatalf("the [DONE] sentinel was lost:\n%s", got)
	}
	if text := concatenatedText(t, got[:done]); text != "dossier [NIR" {
		t.Errorf("before [DONE] the caller would read %q, want the held tail back verbatim:\n%s", text, got)
	}
	if strings.Contains(got[done:], "[NIR") {
		t.Errorf("the tail was delivered a second time, after [DONE]:\n%s", got)
	}
}

// A tail held back when the stream ends still has to reach the caller. It travels
// in a copy of the last delta event, because a bare fragment is not a valid event
// and a client would drop it.
func TestStreamRehydratorFlushesADanglingTail(t *testing.T) {
	stream := "data: " + anthropicDelta("the value is [EMA") + "\n\n"

	got := rehydrate(t, stream, map[string]string{"[EMAIL_1]": "claire@example.fr"})
	if text := concatenatedText(t, got); text != "the value is [EMA" {
		t.Errorf("the caller would read %q, want the unfinished text back verbatim", text)
	}
}

// Events that are not generated text — a start, a stop, a usage report — must
// pass through with their numbers intact. Re-encoding a JSON number through a
// float is how a token count reaches a caller as "1e+06".
func TestStreamRehydratorDoesNotRewriteNumbers(t *testing.T) {
	const line = `data: {"type":"message_delta","usage":{"input_tokens":1000000,"output_tokens":42}}`

	got := rehydrate(t, line+"\n\n", map[string]string{"[EMAIL_1]": "claire@example.fr"})
	for _, want := range []string{"1000000", "42"} {
		if !strings.Contains(got, want) {
			t.Errorf("the number %s did not survive:\n%s", want, got)
		}
	}
}

// A line that is not a data line carries the stream's structure. Reordering or
// rewriting one breaks the protocol rather than the text.
func TestStreamRehydratorLeavesStructureAlone(t *testing.T) {
	const stream = "event: message_start\n" +
		": a comment\n" +
		"\n" +
		"data: {\"type\":\"message_start\"}\n\n"

	got := rehydrate(t, stream, map[string]string{"[EMAIL_1]": "claire@example.fr"})
	for _, want := range []string{"event: message_start", ": a comment"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q was lost:\n%s", want, got)
		}
	}
}

// The whole path, through the proxy: a provider that streams a split token, and a
// caller that must read its own value.
func TestStreamingRoundTripThroughTheProxy(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		// Echo back whatever token the provider was given, split down the
		// middle — which is what a real provider's deltas do to it.
		token := "[EMAIL_1]"
		if i := strings.Index(string(body), "[EMAIL_"); i >= 0 {
			if j := strings.Index(string(body)[i:], "]"); j >= 0 {
				token = string(body)[i : i+j+1]
			}
		}
		cut := len(token) / 2

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, piece := range []string{"Contact: " + token[:cut], token[cut:] + " — done"} {
			fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", anthropicDelta(piece))
			if flusher != nil {
				flusher.Flush()
			}
		}
	})
	agent := newAgent(t, up, nil)

	reply := post(t, agent, "/anthropic/v1/messages", "s1", `{"c":"write to claire@example.fr"}`)
	if ct := reply.header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content type is %q, want an event stream", ct)
	}
	got := reply.body

	if text := concatenatedText(t, got); !strings.Contains(text, "claire@example.fr") {
		t.Errorf("the caller read %q, without its own value", text)
	}
	if strings.Contains(got, "[EMAIL_") {
		t.Errorf("a token reached the caller:\n%s", got)
	}
	// And the provider never had the value in the first place.
	if bodies, _ := up.received(); strings.Contains(strings.Join(bodies, ""), "claire@example.fr") {
		t.Errorf("the value reached the provider: %v", bodies)
	}
}

// A gateway that declares a Content-Length on an event stream declares the length
// of the body it sent, not of the one the agent rewrites. Forwarded, the restored
// body was cut at the provider's length — or, shorter, left the client waiting for
// bytes that never came.
func TestAStreamDeclaringAContentLengthIsDeliveredWhole(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		body := "event: content_block_delta\ndata: " + anthropicDelta("mail [EMAIL_1] now") + "\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = io.WriteString(w, body)
	})
	agent := newAgent(t, up, []string{"fr"})

	// An original longer than its token, so the rewritten body outgrows the length.
	reply := post(t, agent, "/anthropic/v1/messages", "s1", `{"c":"mail claire-la-plus-longue@example.fr"}`)

	if text := concatenatedText(t, reply.body); text != "mail claire-la-plus-longue@example.fr now" {
		t.Errorf("the caller read %q, want the whole restored text", text)
	}
	if !strings.Contains(reply.body, "message_stop") {
		t.Errorf("the stream was cut before its end:\n%s", reply.body)
	}
}

func TestDeltaText(t *testing.T) {
	tests := []struct {
		name  string
		event string
		want  string
		found bool
	}{
		{name: "anthropic", event: anthropicDelta("hello"), want: "hello", found: true},
		{name: "openai", event: openAIDelta("hello"), want: "hello", found: true},
		{name: "no text at all", event: `{"type":"message_stop"}`, found: false},
		{name: "empty choices", event: `{"choices":[]}`, found: false},
		{name: "a choice without a delta", event: `{"choices":[{"finish_reason":"stop"}]}`, found: false},
		{name: "a delta without content", event: `{"choices":[{"delta":{"role":"assistant"}}]}`, found: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			event, err := decodeEvent(tt.event)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}

			got, set, found := deltaText(event)
			if found != tt.found {
				t.Fatalf("found = %v, want %v", found, tt.found)
			}
			if !found {
				return
			}
			if got != tt.want {
				t.Errorf("text = %q, want %q", got, tt.want)
			}

			// The setter has to write where the getter read, or a rewritten
			// event carries the old text.
			set("rewritten")
			if again, _, _ := deltaText(event); again != "rewritten" {
				t.Errorf("after set, text = %q, want %q", again, "rewritten")
			}
		})
	}
}

func anthropicDelta(text string) string {
	return fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)
}

func openAIDelta(text string) string {
	return fmt.Sprintf(`{"choices":[{"index":0,"delta":{"content":%q}}]}`, text)
}

// concatenatedText joins the generated text of every delta in a stream, which is
// what a client actually shows its user. Individual events are an implementation
// detail — the rehydrator is allowed to move characters between them.
func concatenatedText(t *testing.T, stream string) string {
	t.Helper()

	var b strings.Builder
	for line := range strings.Lines(stream) {
		payload, ok := eventPayload(line)
		if !ok {
			continue
		}
		event, err := decodeEvent(payload)
		if err != nil {
			continue
		}
		if text, _, found := deltaText(event); found {
			b.WriteString(text)
		}
	}
	return b.String()
}

// chars splits a string into single-character pieces, to stream text as slowly as
// a provider ever would.
func chars(s string) []string {
	out := make([]string, 0, len(s))
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

// An answer to a session that minted nothing reaches the caller exactly as the
// provider sent it, streamed or buffered.
//
// The rewrite is not byte-preserving — a lone surrogate comes out as U+FFFD, a
// pretty-printed body is compacted, a text ending on `[` is held back for a token
// that cannot arrive, and a tool call's fragments are released as one document — and
// with nothing to put back there is no reason to pay any of that. The counts and the
// tool calls are still read (TestAuditPrintsAToolCallWhenNothingWasMasked), which is
// why this is not the early return that once skipped both.
func TestAnAnswerToAnEmptySessionIsForwardedVerbatim(t *testing.T) {
	stream := "event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Bash"}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":\"ls ["}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a \ud83d ["}}` + "\n\n" +
		": keepalive\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n"
	if got := rehydrate(t, stream, nil); got != stream {
		t.Errorf("a stream for an empty session was rewritten:\n got: %q\nwant: %q", got, stream)
	}

	body := "{\n  \"content\": [{\"type\": \"text\", \"text\": \"a \\ud83d [\"}]\n}"
	up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	agent := newAgent(t, up, []string{"fr"})
	if got := post(t, agent, "/anthropic/v1/messages", "empty", `{"prompt":"list the files"}`); got.body != body {
		t.Errorf("a buffered answer for an empty session was rewritten:\n got: %q\nwant: %q", got.body, body)
	}
}

// Fake mode, where one stand-in is a proper prefix of another — and nothing in
// this file reached it, because every case above is a bracket token and a complete
// token can never be the prefix of another one.
//
// The catalogue makes this ordinary rather than contrived: fake IP addresses are
// minted 192.0.2.1, 192.0.2.2 … 192.0.2.11, so any session that masks eleven
// addresses — a pasted log, the archetypal prompt — holds both "192.0.2.1" and
// "192.0.2.11". Split between two deltas after the shorter one, the fragment is
// itself a complete stand-in: expanded where it lands, the caller is handed the
// wrong original, with its last character sliced off into the next event on top.
func TestStreamRehydratorHoldsAStandInThatIsThePrefixOfAnother(t *testing.T) {
	known := map[string]string{
		"192.0.2.1":  "10.1.1.1",
		"192.0.2.11": "10.2.2.2",
	}

	for _, tt := range []struct {
		name   string
		pieces []string
		want   string
	}{
		{
			// The failure: the first delta ends on a complete shorter stand-in
			// and the second carries the character that made it the longer one.
			name:   "the longer stand-in split after its prefix",
			pieces: []string{"host 192.0.2.1", "1 is down"},
			want:   "host 10.2.2.2 is down",
		},
		{
			// The shorter one really was the whole of it, and it must still be
			// expanded rather than held for ever.
			name:   "the shorter stand-in, whole",
			pieces: []string{"host 192.0.2.1", " is down"},
			want:   "host 10.1.1.1 is down",
		},
		{
			name:   "one character at a time",
			pieces: chars("host 192.0.2.11 is down"),
			want:   "host 10.2.2.2 is down",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stream strings.Builder
			for _, piece := range tt.pieces {
				fmt.Fprintf(&stream, "event: content_block_delta\ndata: %s\n\n", anthropicDelta(piece))
			}
			stream.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			stream.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

			if got := concatenatedText(t, rehydrate(t, stream.String(), known)); got != tt.want {
				t.Errorf("the caller would read %q, want %q", got, tt.want)
			}
		})
	}
}

// A read that fails part-way through an answer is an error to the client, never a
// clean end.
//
// Dropped, the failure was indistinguishable from a complete answer: the buffer went
// out with a nil error and the next Read said io.EOF, so the response closed normally
// and the caller wrote half a sentence into its conversation history as though the
// model had stopped there. The buffered path turns the same failure into a 502, and
// the two halves must not disagree about a truncated answer.
func TestStreamRehydratorReportsAReadFailureAfterDeliveringWhatArrived(t *testing.T) {
	want := errors.New("connection reset by peer")
	stream := "event: content_block_delta\ndata: " + anthropicDelta("Write to [EMAIL_1] to") + "\n\n"

	r := newStreamRehydrator(
		io.NopCloser(io.MultiReader(strings.NewReader(stream), errorReader{want})),
		map[string]string{"[EMAIL_1]": "claire@example.fr"}, nil, nil)

	out, err := io.ReadAll(r)
	if !errors.Is(err, want) {
		t.Errorf("read the truncated stream: err = %v, want %v", err, want)
	}
	// What did arrive is still delivered: it is the caller's own text, and losing it
	// to report the failure would trade one loss for another.
	if !strings.Contains(string(out), "claire@example.fr") {
		t.Errorf("the text that arrived before the failure was dropped:\n%s", out)
	}
}

// errorReader fails on the first read, the way a reset connection does.
type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }

// A name nothing stands for is told about once per time it is written, however the
// stream split it. The log behind it says a name once per session, so a proxy test
// cannot see a name expanded twice — a held tail expanded again, or tool arguments
// read both as deltas and whole — and a count here is the only place that can.
func TestStreamRehydratorReportsAnUnknownNameOnce(t *testing.T) {
	arguments := `{"cmd":"echo [EMAIL_1] [PLATE_553]"}`
	cut := strings.Index(arguments, "PLATE") + 3
	tests := map[string][]string{
		"text": {
			anthropicDelta("Write to [EMAIL_1] about [PLA"),
			anthropicDelta("TE_553] today"),
		},
		"tool call": {
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"Bash"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + jsonString(arguments[:cut]) + `}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + jsonString(arguments[cut:]) + `}}`,
			`{"type":"content_block_stop","index":0}`,
		},
	}
	for name, events := range tests {
		t.Run(name, func(t *testing.T) {
			var stream strings.Builder
			for _, e := range events {
				stream.WriteString("event: x\ndata: " + e + "\n\n")
			}
			r := newStreamRehydrator(io.NopCloser(strings.NewReader(stream.String())),
				map[string]string{"[EMAIL_1]": "claire@example.fr"}, nil, nil)
			var unknown []string
			r.expander.Unknown = func(token string) { unknown = append(unknown, token) }

			if _, err := io.ReadAll(r); err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if len(unknown) != 1 || unknown[0] != "[PLATE_553]" {
				t.Errorf("reported %v, want [PLATE_553] once", unknown)
			}
		})
	}
}

// chatgpt.com streams Codex's answer with no Content-Type at all. Read as a buffered
// JSON answer, the stream was no one document, so its tokens were expanded as flat
// text: an original carrying a quote — the DMS coordinate 48°51'30.2"N — went into
// the event's JSON unescaped, Codex could not parse the event, and retried the turn
// forever. The body names itself a stream by its first line, and is read as one.
func TestAStreamWithNoContentTypeIsReadAsAStream(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		i := strings.Index(string(body), "[GEO_")
		if i < 0 {
			t.Errorf("the coordinate was not masked: %s", body)
			return
		}
		token := string(body)[i : i+strings.Index(string(body)[i:], "]")+1]
		ev, _ := json.Marshal(map[string]any{"type": "response.output_text.done", "text": "at " + token})
		// Deleted rather than left unset: the server would sniff one otherwise.
		w.Header()["Content-Type"] = nil
		fmt.Fprintf(w, "event: response.output_text.done\ndata: %s\n\n", ev)
	})
	agent := newAgent(t, up, []string{"fr"})

	reply := post(t, agent, "/openai/v1/responses", "s1", `{"c":"je suis à 48°51'30.2\"N 2°17'40.2\"E"}`)

	var data string
	for _, line := range strings.Split(reply.body, "\n") {
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			data = d
		}
	}
	var event struct{ Text string }
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		t.Fatalf("the caller was handed an event that is not JSON: %v\n%s", err, reply.body)
	}
	if event.Text != `at 48°51'30.2"N 2°17'40.2"E` {
		t.Errorf("the caller read %q, want the coordinate restored", event.Text)
	}
}
