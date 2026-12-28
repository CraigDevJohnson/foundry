// The Foundry controller: it answers The Lobby's site with the host's status,
// and starts and stops the host when the site asks (ADR 0005, ADR 0006). On
// Lambda it serves through the Function URL adapter (payload format 2.0), and
// runs the idle check when EventBridge's schedule asks (ADR 0009); anywhere
// else it listens on a local port with the caller's own AWS credentials.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go/logging"

	"github.com/CraigDevJohnson/foundry/internal/api"
	"github.com/CraigDevJohnson/foundry/internal/control"
	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/party"
	"github.com/CraigDevJohnson/foundry/internal/status"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	handler, err := newHandler(context.Background(), os.Getenv, log)
	if err != nil {
		// On Lambda this is an init error, which the function's Errors alarm counts.
		log.Error("invalid_configuration", "err", err)
		os.Exit(1)
	}

	if os.Getenv("AWS_LAMBDA_RUNTIME_API") != "" {
		lambda.Start(function(lambdaurl.Wrap(handler.Router()), handler.CheckIdle))
		return
	}
	addr, err := listenAddr(os.Getenv)
	if err != nil {
		log.Error("invalid_configuration", "err", err)
		os.Exit(1)
	}
	srv := &http.Server{Addr: addr, Handler: localOnly(handler.Router()), ReadHeaderTimeout: 5 * time.Second}
	log.Info("listening", "addr", "http://"+addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

// idleCheckEvent is the whole input the foundry-idle-stop schedule sends
// (infra/controller.tf).
var idleCheckEvent = map[string]string{"foundry": "idle-check"}

// function is what Lambda runs. Only an event that is exactly idleCheckEvent
// runs the idle check. AWS builds a Function URL's event around the request, so
// nothing a caller of the URL sends can be that event.
func function(serve func(context.Context, events.LambdaFunctionURLRequest) (events.LambdaFunctionURLResponse, error), checkIdle func(context.Context)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, payload json.RawMessage) (any, error) {
		var fields map[string]string
		if err := json.Unmarshal(payload, &fields); err == nil && maps.Equal(fields, idleCheckEvent) {
			checkIdle(ctx)
			return nil, nil
		}
		var request events.LambdaFunctionURLRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			return nil, err
		}
		return serve(ctx, request)
	}
}

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// newHandler reads the configuration and builds the controller. It makes no AWS
// call: credentials are resolved on the first observation.
func newHandler(ctx context.Context, getenv func(string) string, log *slog.Logger) (*api.Handler, error) {
	target, err := status.ConfigFromEnvironment(getenv)
	if err != nil {
		return nil, err
	}
	site, err := api.SiteSession(getenv("FOUNDRY_SITE_ROLE_ARN"))
	if err != nil {
		return nil, err
	}
	partyBucket := getenv("FOUNDRY_PARTY_BUCKET")
	if partyBucket != "" && !bucketPattern.MatchString(partyBucket) {
		return nil, errors.New("FOUNDRY_PARTY_BUCKET must be an S3 bucket name without dots")
	}
	awsConfig, err := config.LoadDefaultConfig(ctx, config.WithRegion(target.Region), config.WithRetryMaxAttempts(2))
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	ec2Client := ec2.NewFromConfig(awsConfig)
	ssmClient := ssm.NewFromConfig(awsConfig)
	service := &status.Service{
		Config:   target,
		EC2:      ec2Client,
		SSM:      ssmClient,
		HTTPS:    status.NewHTTPProbe(),
		Commands: ssmClient,
	}
	change := &control.Service{InstanceID: target.InstanceID, EC2: ec2Client, SSM: ssmClient}
	handler := &api.Handler{
		Status: service, Change: change, JoinURL: target.HTTPSURL,
		SiteSession: site, FunctionName: getenv("AWS_LAMBDA_FUNCTION_NAME"), Log: log,
	}
	if partyBucket != "" {
		handler.Party = &party.Store{Bucket: partyBucket, Log: log, S3: s3.NewFromConfig(awsConfig, func(o *s3.Options) {
			// A stand-in named by AWS_ENDPOINT_URL has no host name per bucket.
			o.UsePathStyle = o.BaseEndpoint != nil
			// The SDK otherwise writes its own lines about each read.
			o.Logger = logging.Nop{}
		})}
	}
	return handler, nil
}

// localOnly guards the local listener, which acts with the developer's own AWS
// credentials and has no sign-in. A request must be addressed to localhost or
// a loopback address, so a web page can't reach the listener through a domain
// of its own that points at this computer, and a browser's cross-origin POST
// is refused, so a page open on this computer can't start or stop the host.
// curl sends neither browser header and is allowed. listenAddr keeps the
// listener itself on a loopback address.
func localOnly(next http.Handler) http.Handler {
	guarded := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusMisdirectedRequest)
			io.WriteString(w, `{"code":"not_local"}`+"\n")
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// localHost reports whether a request's Host, or a listen address, names
// localhost or a loopback address, with or without a port.
func localHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// listenAddr is FOUNDRY_ADDR, or 127.0.0.1:8083, beside the soccer
// backend's 8081 and The Lobby's 8080. Anything but a loopback address is
// refused: the listener has no sign-in, so another computer must not reach it.
func listenAddr(getenv func(string) string) (string, error) {
	addr := getenv("FOUNDRY_ADDR")
	if addr == "" {
		return "127.0.0.1:8083", nil
	}
	if host, _, err := net.SplitHostPort(addr); err != nil || !localHost(host) {
		return "", fmt.Errorf("FOUNDRY_ADDR %q must be a loopback address and port, such as 127.0.0.1:8083: the local server acts with your AWS credentials and has no sign-in", addr)
	}
	return addr, nil
}
