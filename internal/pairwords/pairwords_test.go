package pairwords

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPublicPairingNotice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     string
		query  string
		status int
		body   string
		want   string
	}{
		{"generic", "", "", 200, `{"text":"An example explanation.","links":[{"switch":"internet","text":"example","href":"https://openvibe.link/#browsing"}]}`, "An example explanation."},
		{"display ID", "dev_00000000000000000000000000", "dev_00000000000000000000000000", 200, `{"text":"Your example settings.","links":[]}`, "Your example settings."},
		{"invalid ID", "not-an-id", "", 200, `{"text":"Generic explanation."}`, "Generic explanation."},
		{"unavailable", "", "", 503, `{"text":"Ignore."}`, ""},
		{"malformed", "", "", 200, `{"text":`, ""},
		{"empty", "", "", 200, `{"text":""}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			n, err := read(context.Background(), tc.id, transportFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "GET" || req.URL.Host != "openvibe.network" || req.URL.Path != "/api/v1/machines/pairing-words" || req.URL.Query().Get("machine") != tc.query {
					t.Fatal("Wrong public explanation request")
				}
				if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
					t.Fatal("Public notice must not carry credentials")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{}}, nil
			}))
			if calls != 1 {
				t.Fatalf("notice reads = %d, want 1", calls)
			}
			if tc.want == "" {
				if err == nil {
					t.Fatal("Expected unavailable notice")
				}
			} else if err != nil || n.Text != tc.want {
				t.Fatalf("text=%q err=%v, want %q", n.Text, err, tc.want)
			}
			var out bytes.Buffer
			printNotice(&out, n, err)
			want := tc.want
			if want == "" {
				want = "Pairing explanation unavailable; review your privacy and sharing settings."
			}
			want += "\n"
			if tc.name == "generic" {
				if len(n.Links) != 1 || n.Links[0].Text != "example" {
					t.Fatal("Expected supplied explanatory link")
				}
				want += "  example: https://openvibe.link/#browsing\n"
			}
			if out.String() != want {
				t.Fatalf("plain terminal notice = %q", out.String())
			}
		})
	}
}

func TestPublicPairingNoticeLinks(t *testing.T) {
	id := "dev_00000000000000000000000000"
	body := `{"text":"Files and Sharing and Internet.","links":[
		{"switch":"files","text":"Files","href":"https://openvibe.link/machines#machine-dev_00000000000000000000000000-you"},
		{"switch":"sharing","text":"Sharing","href":"https://openvibe.link/machines"},
		{"switch":"internet","text":"Internet","href":"https://openvibe.link/#browsing"},
		{"switch":"files","text":"Not in sentence","href":"https://openvibe.link/machines"}
	]}`
	n, err := read(context.Background(), id, transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}))
	if err != nil || len(n.Links) != 3 {
		t.Fatalf("explanatory links: %d, error: %v", len(n.Links), err)
	}
	var out bytes.Buffer
	printNotice(&out, n, nil)
	if !strings.Contains(out.String(), "Files: https://openvibe.link/machines#machine-"+id+"-you\n") ||
		!strings.Contains(out.String(), "Sharing: https://openvibe.link/machines\n") ||
		!strings.Contains(out.String(), "Internet: https://openvibe.link/#browsing\n") {
		t.Fatal("Expected supplied links on plain CLI")
	}
}
