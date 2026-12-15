// Package lambdaurl serves the controller's HTTP routes through a buffered Lambda Function URL.
package lambdaurl

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/aws/aws-lambda-go/events"
)

type callerKey struct{}

// CallerARN returns the caller AWS verified, or an empty string without IAM.
func CallerARN(ctx context.Context) string {
	arn, _ := ctx.Value(callerKey{}).(string)
	return arn
}

// Wrap adapts the controller's JSON and empty responses to Function URL events.
func Wrap(handler http.Handler) func(context.Context, events.LambdaFunctionURLRequest) (events.LambdaFunctionURLResponse, error) {
	return func(ctx context.Context, event events.LambdaFunctionURLRequest) (events.LambdaFunctionURLResponse, error) {
		var body io.Reader = strings.NewReader(event.Body)
		if event.IsBase64Encoded {
			decoded, err := base64.StdEncoding.DecodeString(event.Body)
			if err != nil {
				return events.LambdaFunctionURLResponse{}, err
			}
			body = bytes.NewReader(decoded)
		}

		rc := event.RequestContext
		var arn string
		if rc.Authorizer != nil && rc.Authorizer.IAM != nil {
			arn = rc.Authorizer.IAM.UserARN
		}
		ctx = context.WithValue(ctx, callerKey{}, arn)

		path := cmp.Or(event.RawPath, rc.HTTP.Path)
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		req, err := http.NewRequestWithContext(ctx, strings.ToUpper(rc.HTTP.Method), "https://"+rc.DomainName+path, body)
		if err != nil {
			return events.LambdaFunctionURLResponse{}, err
		}
		req.URL.RawQuery = event.RawQueryString
		if req.URL.RawQuery == "" && len(event.QueryStringParameters) > 0 {
			query := url.Values{}
			for name, value := range event.QueryStringParameters {
				query.Set(name, value)
			}
			req.URL.RawQuery = query.Encode()
		}
		req.RequestURI = req.URL.RequestURI()
		for name, value := range event.Headers {
			// Function URLs combine repeated headers. Restore the separate
			// values so Header.Get still reads the first Member.
			if strings.EqualFold(name, "X-Lobby-Member") {
				for member := range strings.SplitSeq(value, ",") {
					req.Header.Add(name, strings.Trim(member, " "))
				}
				continue
			}
			req.Header.Set(name, value)
		}

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		headers := make(map[string]string, len(recorder.Header()))
		for name, values := range recorder.Header() {
			headers[name] = strings.Join(values, ",")
		}
		return events.LambdaFunctionURLResponse{
			StatusCode: recorder.Code,
			Headers:    headers,
			Body:       recorder.Body.String(),
			Cookies:    []string{},
		}, nil
	}
}
