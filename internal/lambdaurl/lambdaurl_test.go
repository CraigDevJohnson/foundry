package lambdaurl

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/events"
)

func TestRequestContextAndTarget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	handle := Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Err() != context.Canceled {
			t.Error("request lost the invocation's cancellation")
		}
		io.WriteString(w, r.RequestURI)
	}))
	event := events.LambdaFunctionURLRequest{
		RawPath:               "/raw%2Fpath",
		RawQueryString:        "q=a%20b&q=c",
		QueryStringParameters: map[string]string{"q": "a&b"},
		RequestContext: events.LambdaFunctionURLRequestContext{
			HTTP: events.LambdaFunctionURLRequestContextHTTPDescription{Method: http.MethodGet, Path: "/fallback"},
		},
	}
	response, err := handle(ctx, event)
	if err != nil || response.Body != "/raw%2Fpath?q=a%20b&q=c" {
		t.Fatalf("raw request target %q, err=%v", response.Body, err)
	}
	event.RawPath, event.RawQueryString = "", ""
	response, err = handle(ctx, event)
	if err != nil || response.Body != "/fallback?q=a%26b" {
		t.Fatalf("fallback request target %q, err=%v", response.Body, err)
	}
}
