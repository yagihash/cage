package gate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type postTransport func(*http.Request) (*http.Response, error)

func (f postTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(r *http.Request, code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}
}

func TestReviewPostsOnTheCommitAndTellsARefusal(t *testing.T) {
	var got map[string]any
	code := http.StatusOK
	gh := &GitHub{Base: "https://api.github.com", Token: func(context.Context, string) (string, error) { return "t", nil },
		HTTPClient: &http.Client{Transport: postTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/pulls/7/reviews" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			got = nil
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			return answer(r, code, `{"message":"Unprocessable"}`), nil
		})}}
	err := gh.Review(context.Background(), "o/r", 7, "abc", "REQUEST_CHANGES", "body", []LineComment{{Path: "a.go", Line: 3, Body: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := got["comments"].([]any)
	if got["commit_id"] != "abc" || got["event"] != "REQUEST_CHANGES" || got["body"] != "body" || len(c) != 1 ||
		c[0].(map[string]any)["side"] != "RIGHT" || c[0].(map[string]any)["line"] != float64(3) || c[0].(map[string]any)["path"] != "a.go" {
		t.Errorf("posted %v", got)
	}
	if err := gh.Review(context.Background(), "o/r", 7, "abc", "APPROVE", "fine", nil); err != nil {
		t.Fatal(err)
	} else if _, has := got["comments"]; has {
		t.Errorf("a review without line comments posted %v", got)
	}
	code = http.StatusUnprocessableEntity
	if err := gh.Review(context.Background(), "o/r", 7, "abc", "APPROVE", "fine", nil); !IsUnprocessable(err) {
		t.Errorf("422: err = %v", err)
	}
	code = http.StatusBadGateway
	var s *StatusError
	if err := gh.Review(context.Background(), "o/r", 7, "abc", "APPROVE", "fine", nil); IsUnprocessable(err) || !errors.As(err, &s) || s.Code != 502 {
		t.Errorf("502: err = %v", err)
	}
}

func TestThreadCommentSaysWhoseAndWhere(t *testing.T) {
	gh := &GitHub{Base: "https://api.github.com", Token: func(context.Context, string) (string, error) { return "t", nil },
		HTTPClient: &http.Client{Transport: postTransport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/repos/o/r/pulls/comments/11":
				return answer(r, 200, `{"user":{"login":"a-review[bot]"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/7"}`), nil
			case "/repos/o/r/pulls/comments/12":
				return answer(r, 200, `{"user":{"login":"a-review[bot]"},"pull_request_url":"","in_reply_to_id":11}`), nil
			}
			return answer(r, 404, `{}`), nil
		})}}
	if c, err := gh.ThreadComment(context.Background(), "o/r", 11); err != nil || c != (ThreadComment{Author: "a-review[bot]", Pull: 7}) {
		t.Errorf("comment = %+v, err %v", c, err)
	}
	if c, err := gh.ThreadComment(context.Background(), "o/r", 12); err != nil || !c.Reply || c.Pull != 0 {
		t.Errorf("reply = %+v, err %v", c, err)
	}
	if _, err := gh.ThreadComment(context.Background(), "o/r", 13); !IsNotFound(err) {
		t.Errorf("missing: err = %v", err)
	}
}
