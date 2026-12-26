package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// stepCaller records every machine_use call and answers from a script.
type stepCaller struct {
	calls  []string
	refuse map[int]string
	answer func(i int) string
}

func (s *stepCaller) Call(name string, args json.RawMessage) (json.RawMessage, error) {
	s.calls = append(s.calls, name+" "+string(args))
	i := len(s.calls)
	if why, ok := s.refuse[i]; ok {
		return nil, errors.New(why)
	}
	if s.answer != nil {
		return json.RawMessage(s.answer(i)), nil
	}
	return json.RawMessage(`{"n":` + string(rune('0'+i)) + `}`), nil
}

const machine = "lnk_01J8Z4M2Q0R7T9YV3K6N8P1W2Z"

func batchCall(t *testing.T, opt Options, c Caller, args string) map[string]any {
	t.Helper()
	input := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"machine_use_batch","arguments":` + args + `}}` + "\n"
	var out bytes.Buffer
	if err := ServeOptions(strings.NewReader(input), &out, c, opt); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatalf("reply %q: %v", out.String(), err)
	}
	return reply
}

func combined(t *testing.T, reply map[string]any) batchAnswer {
	t.Helper()
	result, ok := reply["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", reply)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var a, structured batchAnswer
	if err := json.Unmarshal([]byte(text), &a); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result["structuredContent"].(map[string]any)["data"])
	if err := json.Unmarshal(raw, &structured); err != nil {
		t.Fatal(err)
	}
	if again, _ := json.Marshal(structured); string(again) != text {
		t.Fatalf("the text and the structured answer differ: %s / %s", text, again)
	}
	return a
}

const lookClickLook = `{"machine":"` + machine + `","steps":[` +
	`{"scope":"screen","action":"screen","data":{"max_width":960}},` +
	`{"scope":"computer","action":"input","data":{"action":"click","x":10,"y":20}},` +
	`{"scope":"screen","action":"screen"}]}`

func TestBatchIsOffByDefault(t *testing.T) {
	var out bytes.Buffer
	if err := Serve(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out, &stepCaller{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), BatchTool) {
		t.Fatalf("offered without the switch: %s", out.String())
	}
	c := &stepCaller{}
	reply := batchCall(t, Options{}, c, lookClickLook)
	if reply["error"] == nil || len(c.calls) != 0 {
		t.Fatalf("ran without the switch: %v, calls %v", reply, c.calls)
	}
}

func TestBatchListedWhenOn(t *testing.T) {
	var out bytes.Buffer
	if err := ServeOptions(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out, &stepCaller{}, Options{Batch: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"name":"`+BatchTool+`"`) || !strings.Contains(out.String(), `"maxItems":8`) {
		t.Fatalf("not listed: %s", out.String())
	}
	for _, tool := range Tools {
		if tool.Name == BatchTool {
			t.Fatal("the batch tool is in the default list")
		}
	}
}

func TestBatchRunsEachStepAsMachineUse(t *testing.T) {
	c := &stepCaller{}
	reply := batchCall(t, Options{Batch: true}, c, lookClickLook)
	want := []string{
		`machine_use {"action":"screen","data":{"max_width":960},"machine":"` + machine + `","scope":"screen"}`,
		`machine_use {"action":"input","data":{"action":"click","x":10,"y":20},"machine":"` + machine + `","scope":"computer"}`,
		`machine_use {"action":"screen","machine":"` + machine + `","scope":"screen"}`,
	}
	if strings.Join(c.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(c.calls, "\n"))
	}
	result := reply["result"].(map[string]any)
	if result["isError"] != nil {
		t.Fatalf("a clean batch is an error: %v", result)
	}
	a := combined(t, reply)
	if a.Machine != machine || a.Ran != 3 || a.Of != 3 || a.Stopped != "" || len(a.Steps) != 3 {
		t.Fatalf("answer: %+v", a)
	}
	for i, s := range a.Steps {
		if !s.OK || s.Step != i+1 || string(s.Data) != `{"n":`+string(rune('1'+i))+`}` {
			t.Fatalf("step %d: %+v", i+1, s)
		}
	}
	if a.Steps[1].Scope != "computer" || a.Steps[1].Action != "input" {
		t.Fatalf("step 2 named %s %s", a.Steps[1].Scope, a.Steps[1].Action)
	}
}

func TestBatchStopsAtTheFirstRefusal(t *testing.T) {
	c := &stepCaller{refuse: map[int]string{2: "the person said no"}}
	reply := batchCall(t, Options{Batch: true}, c, lookClickLook)
	if len(c.calls) != 2 {
		t.Fatalf("ran after a refusal: %v", c.calls)
	}
	if reply["result"].(map[string]any)["isError"] != true {
		t.Fatal("a refused step is not an error")
	}
	a := combined(t, reply)
	if a.Ran != 2 || a.Stopped != "step 2 failed" || !a.Steps[0].OK || a.Steps[1].Error != "the person said no" || !a.Steps[2].Skipped || a.Steps[2].OK {
		t.Fatalf("answer: %+v", a)
	}
}

func TestBatchRefusedWholeBeforeAnyStep(t *testing.T) {
	steps := func(n int) string {
		s := make([]string, n)
		for i := range s {
			s[i] = `{"scope":"screen","action":"screen"}`
		}
		return strings.Join(s, ",")
	}
	for name, args := range map[string]string{
		"too many":        `{"machine":"` + machine + `","steps":[` + steps(MaxBatchSteps+1) + `]}`,
		"none":            `{"machine":"` + machine + `","steps":[]}`,
		"no machine":      `{"steps":[` + steps(1) + `]}`,
		"empty machine":   `{"machine":"","steps":[` + steps(1) + `]}`,
		"bad last scope":  `{"machine":"` + machine + `","steps":[` + steps(2) + `,{"scope":"admin","action":"screen"}]}`,
		"empty action":    `{"machine":"` + machine + `","steps":[` + steps(1) + `,{"scope":"computer","action":""}]}`,
		"data not object": `{"machine":"` + machine + `","steps":[{"scope":"computer","action":"input","data":"click"}]}`,
		"extra step key":  `{"machine":"` + machine + `","steps":[{"scope":"screen","action":"screen","grant":"x"}]}`,
		"extra key":       `{"machine":"` + machine + `","steps":[` + steps(1) + `],"level":"full"}`,
		"step not object": `{"machine":"` + machine + `","steps":["screen"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := &stepCaller{}
			reply := batchCall(t, Options{Batch: true}, c, args)
			if reply["error"] == nil || len(c.calls) != 0 {
				t.Fatalf("accepted: %v, calls %v", reply, c.calls)
			}
		})
	}
}

func TestBatchTimeAndSizeBounds(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	clock := time.Unix(1000, 0)
	now = func() time.Time { return clock }
	c := &stepCaller{answer: func(int) string { clock = clock.Add(BatchBudget + time.Second); return `{}` }}
	a := combined(t, batchCall(t, Options{Batch: true}, c, lookClickLook))
	if len(c.calls) != 1 || a.Ran != 1 || a.Stopped != "the batch ran out of time" || !a.Steps[1].Skipped || !a.Steps[2].Skipped {
		t.Fatalf("time: %+v, calls %d", a, len(c.calls))
	}
	now = time.Now
	big := `"` + strings.Repeat("x", MaxBatchBytes/2-16) + `"`
	c = &stepCaller{answer: func(int) string { return big }}
	a = combined(t, batchCall(t, Options{Batch: true}, c, lookClickLook))
	if a.Ran != 3 || a.Stopped != "step 3 answered too much" || !a.Steps[1].OK || a.Steps[2].OK || a.Steps[2].Data != nil || a.Steps[2].Error == "" {
		t.Fatalf("size: stopped %q ran %d", a.Stopped, a.Ran)
	}
}

// cancellingCaller cancels the batch from the client side while its first step
// runs, the way a CLI does when its person presses stop or its tool call times
// out, and waits until the server has read the cancellation.
type cancellingCaller struct {
	stepCaller
	client *io.PipeWriter
	t      *testing.T
	wrote  chan struct{}
}

func (c *cancellingCaller) Call(name string, args json.RawMessage) (json.RawMessage, error) {
	if len(c.calls) == 0 {
		read := make(chan struct{})
		go func() {
			defer close(read)
			_, _ = io.WriteString(c.client, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7,"reason":"stopped"}}`+"\n")
			// This write returns only once the server has taken the line above.
			_, _ = io.WriteString(c.client, `{"jsonrpc":"2.0","id":8,"method":"ping"}`+"\n")
		}()
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			c.t.Error("the server did not read the cancellation while the batch ran")
		}
		close(c.wrote)
	}
	return c.stepCaller.Call(name, args)
}

func TestBatchStopsWhenTheClientCancels(t *testing.T) {
	in, client := io.Pipe()
	c := &cancellingCaller{client: client, t: t, wrote: make(chan struct{})}
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- ServeOptions(in, &out, c, Options{Batch: true})
	}()
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"machine_use_batch","arguments":`+lookClickLook+`}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","id":9,"method":"ping"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	<-c.wrote
	client.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(c.calls) != 1 {
		t.Fatalf("steps ran after the client cancelled the batch: %v", c.calls)
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(out.String(), "\n", 2)[0]), &reply); err != nil {
		t.Fatalf("reply %q: %v", out.String(), err)
	}
	a := combined(t, reply)
	if a.Ran != 1 || a.Stopped != "the batch was cancelled" || !a.Steps[1].Skipped || !a.Steps[2].Skipped {
		t.Fatalf("answer: %+v", a)
	}
	if !strings.Contains(out.String(), `"id":8`) || !strings.Contains(out.String(), `"id":9`) {
		t.Fatalf("the messages read during the batch were not answered: %s", out.String())
	}
}

// queueingCaller, while the first step of a batch runs, has the client send
// more lines (a call queued behind the batch, a cancellation) and waits until
// the server has read them.
type queueingCaller struct {
	stepCaller
	client *io.PipeWriter
	during string
	t      *testing.T
	wrote  chan struct{}
}

func (c *queueingCaller) Call(name string, args json.RawMessage) (json.RawMessage, error) {
	if len(c.calls) == 0 {
		read := make(chan struct{})
		go func() {
			defer close(read)
			_, _ = io.WriteString(c.client, c.during)
			// This write returns only once the server has taken the lines above.
			_, _ = io.WriteString(c.client, `{"jsonrpc":"2.0","id":99,"method":"ping"}`+"\n")
		}()
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			c.t.Error("the server did not read the lines sent while the batch ran")
		}
		close(c.wrote)
	}
	return c.stepCaller.Call(name, args)
}

// A call that waited behind a batch, and that the client cancelled while it
// waited, must not start once the batch is done: the person pressed stop.
func TestCallQueuedBehindABatchIsNotStartedOnceCancelled(t *testing.T) {
	in, client := io.Pipe()
	click := `{"machine":"` + machine + `","scope":"computer","action":"input","data":{"action":"click","x":10,"y":20}}`
	c := &queueingCaller{client: client, t: t, wrote: make(chan struct{}), during: `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"machine_use","arguments":` + click + `}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":8,"reason":"stopped"}}` + "\n"}
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- ServeOptions(in, &out, c, Options{Batch: true})
	}()
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"machine_use_batch","arguments":`+lookClickLook+`}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	<-c.wrote
	client.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(c.calls) != 3 {
		t.Fatalf("the cancelled call ran after the batch: %v", c.calls)
	}
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var reply map[string]any
		if err := json.Unmarshal([]byte(line), &reply); err != nil {
			t.Fatalf("reply %q: %v", line, err)
		}
		replies = append(replies, reply)
	}
	if len(replies) != 3 || replies[1]["id"] != float64(8) {
		t.Fatalf("replies: %s", out.String())
	}
	if result, _ := replies[1]["result"].(map[string]any); result == nil || result["isError"] != true || !strings.Contains(out.String(), "cancelled") {
		t.Fatalf("the cancelled call is not answered as cancelled: %v", replies[1])
	}
	if a := combined(t, replies[0]); a.Ran != 3 || a.Stopped != "" {
		t.Fatalf("the batch, not cancelled, stopped: %+v", a)
	}
}

// With the batch switch on, machine_use_details is still offered and answered by this process alone (no Link), and the
// batch points an agent to it for a step's data, as machine_use does.
func TestBatchKeepsMachineUseDetails(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"machine_use_details","arguments":{"scope":"screen","action":"screen"}}}` + "\n"
	var out bytes.Buffer
	if err := ServeOptions(strings.NewReader(input), &out, nil, Options{Batch: true}); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&out)
	var list struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := dec.Decode(&list); err != nil {
		t.Fatal(err)
	}
	names := map[string]Tool{}
	for _, tool := range list.Result.Tools {
		names[tool.Name] = tool
	}
	if _, ok := names[DetailsTool]; !ok {
		t.Fatalf("details not listed with the batch on: %v", names)
	}
	if !strings.Contains(names[BatchTool].Description, DetailsTool) {
		t.Fatalf("the batch does not point to %s: %q", DetailsTool, names[BatchTool].Description)
	}
	var details struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := dec.Decode(&details); err != nil {
		t.Fatal(err)
	}
	if details.Error != nil || details.Result.IsError || len(details.Result.Content) != 1 || !strings.Contains(details.Result.Content[0].Text, "machine_use_details@") {
		t.Fatalf("details not answered without a Link: %+v", details)
	}
}
