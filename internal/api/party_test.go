package api

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/CraigDevJohnson/foundry/internal/lambdaurl"
	"github.com/CraigDevJohnson/foundry/internal/party"
)

const (
	currentKey = "exports/current/test-world"
	partyPath  = "/parties/test-world"

	// The calls that serve one portrait, as fakeS3 names them.
	readFooter   = "GET " + currentKey + " bytes=-65536"
	readOriginal = "GET " + currentKey + " bytes=0-"
	readSmall    = "GET exports/small/test-world/export-a/m1.jpg"
	keepSmall    = "PUT exports/small/test-world/export-a/m1.jpg"
	confirm      = "HEAD " + currentKey
)

// fakeS3 answers the real SDK in place of its HTTP client. Each request sees
// one stored object, and Range and If-Match behave as they do in S3.
type fakeS3 struct {
	t        *testing.T
	objects  map[string][]byte
	calls    []string
	missing  int // the answer for a missing key
	pageSize int
	// before runs ahead of each call. An answer other than nil is returned
	// in place of the object.
	before func(call string, r *http.Request) (*http.Response, error)
}

func (f *fakeS3) Do(r *http.Request) (*http.Response, error) {
	bucketPath, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucketPath != "party-bucket" {
		f.t.Errorf("bucket %q", bucketPath)
	}
	query := r.URL.Query()
	call := r.Method + " " + key
	if key == "" {
		call = "LIST " + query.Get("prefix")
	}
	if part := r.Header.Get("Range"); part != "" {
		call += " " + part
	}
	f.calls = append(f.calls, call)
	if strings.HasPrefix(call, readOriginal) || call == confirm {
		if etag := r.Header.Get("If-Match"); len(etag) < 3 || etag[0] != '"' {
			f.t.Errorf("%s: If-Match %q", call, etag)
		}
	}
	if f.before != nil {
		if response, err := f.before(call, r); response != nil || err != nil {
			return response, err
		}
	}
	w := httptest.NewRecorder()
	switch {
	case r.Method == http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Error(err)
		}
		if !strings.HasPrefix(key, "exports/small/") || r.Header.Get("Content-Type") != "image/jpeg" {
			f.t.Errorf("unexpected cache write %s with content type %q", call, r.Header.Get("Content-Type"))
		}
		f.objects[key] = body
	case key == "":
		f.list(w, query.Get("prefix"), query.Get("continuation-token"), query.Get("max-keys"))
	default:
		body, found := f.objects[key]
		if !found {
			return refuseWith(f.missing), nil
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, md5.Sum(body)))
		w.Header().Set("x-amz-meta-private", "stored-metadata")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	}
	return w.Result(), nil
}

// list answers a page of keys. The continuation token is the next page's offset.
func (f *fakeS3) list(w http.ResponseWriter, prefix, token, maxKeys string) {
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(f.objects)), func(key string) bool { return !strings.HasPrefix(key, prefix) })
	from, _ := strconv.Atoi(token)
	size := f.pageSize
	if n, err := strconv.Atoi(maxKeys); err == nil {
		size = n
	}
	to := min(from+size, len(keys))
	fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>%t</IsTruncated>", to-from, to < len(keys))
	if to < len(keys) {
		fmt.Fprintf(w, "<NextContinuationToken>%d</NextContinuationToken>", to)
	}
	for _, key := range keys[from:to] {
		fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", key)
	}
	fmt.Fprint(w, "</ListBucketResult>")
}

// refuseWith is an S3 error with details no answer or log line may repeat.
func refuseWith(code int) *http.Response {
	w := httptest.NewRecorder()
	w.WriteHeader(code)
	fmt.Fprint(w, "<Error><Code>ProviderCode</Code><Message>provider detail</Message><Key>"+currentKey+"</Key></Error>")
	return w.Result()
}

func (f *fakeS3) since() []string {
	calls := f.calls
	f.calls = nil
	return calls
}

// newParty serves the routes over fake S3, and fails the test if one asks EC2
// or Systems Manager for anything.
func newParty(t *testing.T) (*fakeS3, func(method, path, caller string) events.LambdaFunctionURLResponse, *bytes.Buffer) {
	f := &fakeS3{t: t, objects: map[string][]byte{}, missing: http.StatusForbidden, pageSize: 1000}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	h := &Handler{
		Status: refuse(t), Change: unchanged{t}, JoinURL: joinURL, SiteSession: siteSession, Log: log,
		Party: &party.Store{Bucket: "party-bucket", Log: log, S3: s3.New(s3.Options{
			Region: "us-west-2", UsePathStyle: true, RetryMaxAttempts: 1, HTTPClient: f,
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
			}),
		})},
	}
	adapter := lambdaurl.Wrap(h.Router())
	return f, func(method, path, caller string) events.LambdaFunctionURLResponse {
		t.Helper()
		event := statusRequest(path, caller)
		event.RequestContext.HTTP.Method = method
		response, err := adapter(context.Background(), event)
		if err != nil {
			t.Fatal(err)
		}
		checkPrivate(t, response, logs.String())
		return response
	}, logs
}

// checkPrivate looks for anything S3, a party or a caller must not leave behind.
func checkPrivate(t *testing.T, response events.LambdaFunctionURLResponse, logs string) {
	t.Helper()
	for name := range response.Headers {
		if name != "Content-Type" && name != "Cache-Control" && name != "Allow" {
			t.Errorf("header %s", name)
		}
	}
	answer := fmt.Sprint(response.Headers, response.Body)
	for _, private := range []string{"party-bucket", "exports/", "ProviderCode", "provider detail", "stored-metadata", "lengths", "amazonaws", "arn:aws"} {
		if strings.Contains(answer, private) || strings.Contains(logs, private) {
			t.Errorf("%q in the answer %s or the logs %s", private, answer, logs)
		}
	}
	for _, private := range []string{"test-world", "export-a", "Sky", "Pebble", "m1c1"} {
		if strings.Contains(logs, private) {
			t.Errorf("%q in the logs %s", private, logs)
		}
	}
}

// picture is a PNG of one grey shade.
func picture(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 60, 80))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

const members = `[{"id":"m1","name":"Sky","summary":"Level 5 dwarf cleric","portrait":true,"companions":[{"id":"m1c1","name":"Pebble","portrait":true}]},` +
	`{"id":"m2","name":"Oak","portrait":false,"companions":[]}]`

func manifestJSON(export string) string {
	return `{"export":"` + export + `","exported_at":"2026-12-26T23:15:04Z","members":` + members + `}`
}

// object is what the host uploads for the party in members.
func object(export string, member, companion []byte) []byte {
	footer := fmt.Sprintf(`{"manifest":%s,"lengths":[%d,%d]}`, manifestJSON(export), len(member), len(companion))
	return slices.Concat(member, companion, []byte(footer+strings.Repeat(" ", 65536-len(footer))))
}

// shade checks a portrait's answer and returns its grey shade.
func shade(t *testing.T, response events.LambdaFunctionURLResponse) uint8 {
	t.Helper()
	if response.StatusCode != http.StatusOK || !response.IsBase64Encoded || response.Headers["Content-Type"] != "image/jpeg" || response.Headers["Cache-Control"] != "no-store" {
		t.Fatalf("%d base64=%t %v %.100s", response.StatusCode, response.IsBase64Encoded, response.Headers, response.Body)
	}
	data, err := base64.StdEncoding.DecodeString(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := party.ValidatePortrait(data); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return color.GrayModel.Convert(img.At(192, 192)).(color.Gray).Y
}

func portraitPath(export, id string) string { return partyPath + "/" + export + "/portraits/" + id }

const site = siteSession + "site"

func TestPartyRoutes(t *testing.T) {
	f, ask, _ := newParty(t)
	member, companion := picture(t, 40), picture(t, 200)
	f.objects[currentKey] = object("export-a", member, companion)

	response := ask(http.MethodGet, "/parties", site)
	checkLambdaResponse(t, response, http.StatusOK, "")
	if response.Body != `{"worlds":["test-world"]}`+"\n" {
		t.Errorf("worlds %s", response.Body)
	}
	response = ask(http.MethodGet, partyPath, site)
	checkLambdaResponse(t, response, http.StatusOK, "")
	var got, want any
	if err := errors.Join(json.Unmarshal([]byte(response.Body), &got), json.Unmarshal([]byte(manifestJSON("export-a")), &want)); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("party %s", response.Body)
	}
	if calls := f.since(); !slices.Equal(calls, []string{"LIST exports/current/", readFooter}) {
		t.Errorf("calls %q", calls)
	}

	original := readOriginal + strconv.Itoa(len(member)-1)
	if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site)); got != 40 {
		t.Errorf("member's shade %d", got)
	}
	if calls := f.since(); !slices.Equal(calls, []string{readFooter, readSmall, "LIST exports/small/test-world/export-a/m1.jpg", original, keepSmall, confirm}) {
		t.Errorf("first read's calls %q", calls)
	}
	if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site)); got != 40 {
		t.Errorf("kept shade %d", got)
	}
	if calls := f.since(); !slices.Equal(calls, []string{readFooter, readSmall, confirm}) {
		t.Errorf("second read's calls %q", calls)
	}
	if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1c1"), site)); got != 200 {
		t.Errorf("companion's shade %d", got)
	}

	for path, contentType := range map[string]string{"/parties": "application/json", partyPath: "application/json", portraitPath("export-a", "m1"): "image/jpeg"} {
		response := ask(http.MethodHead, path, site)
		if response.StatusCode != http.StatusOK || response.Body != "" || response.IsBase64Encoded || response.Headers["Content-Type"] != contentType || response.Headers["Cache-Control"] != "no-store" {
			t.Errorf("HEAD %s: %+v", path, response)
		}
	}
}

func TestPartiesListsEveryPage(t *testing.T) {
	f, ask, _ := newParty(t)
	checkLambdaResponse(t, ask(http.MethodGet, "/parties", site), http.StatusOK, `{"worlds":[]}`)
	f.pageSize = 2
	for _, name := range []string{"a", "b", "c", "d", "e", "Not A World", "nested/world", ""} {
		f.objects["exports/current/"+name] = nil
	}
	f.objects["exports/small/f/export-a/m1.jpg"] = nil
	f.since()
	checkLambdaResponse(t, ask(http.MethodGet, "/parties", site), http.StatusOK, `{"worlds":["a","b","c","d","e"]}`)
	if calls := f.since(); len(calls) != 4 {
		t.Errorf("calls %q", calls)
	}
	f.before = func(string, *http.Request) (*http.Response, error) {
		if len(f.calls) == 3 {
			return refuseWith(http.StatusInternalServerError), nil
		}
		return nil, nil
	}
	checkLambdaResponse(t, ask(http.MethodGet, "/parties", site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
}

// Nobody but the controller's own site learns that the routes exist, and
// nothing is read from S3 for them.
func TestPartyRequiresSiteSession(t *testing.T) {
	f, ask, _ := newParty(t)
	f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
	for _, caller := range []string{
		"", siteSession, siteSession + "wrong/path",
		"arn:aws:sts::123456789012:assumed-role/site-prod-server/site",
		"arn:aws:sts::999999999999:assumed-role/site-dev-server/site",
		"arn:aws:sts::123456789012:assumed-role/Operator/operator",
	} {
		for _, path := range []string{"/parties", partyPath, portraitPath("export-a", "m1"), "/parties/", "/parties/BAD", portraitPath("", "m1")} {
			checkLambdaResponse(t, ask(http.MethodGet, path, caller), http.StatusNotFound, `{"code":"not_found"}`)
		}
	}
	if calls := f.since(); calls != nil {
		t.Errorf("calls %q", calls)
	}

	noBucket, _ := changeServer(refuse(t), &changer{})
	for _, path := range []string{"/parties", partyPath, "/parties/"} {
		response, err := lambdaurl.Wrap(noBucket)(t.Context(), statusRequest(path, site))
		if err != nil {
			t.Fatal(err)
		}
		checkLambdaResponse(t, response, http.StatusNotFound, `{"code":"not_found"}`)
	}
}

func TestPartyRefusesPathsWithoutReading(t *testing.T) {
	f, ask, _ := newParty(t)
	f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
	for path, code := range map[string]string{
		"/parties/":                                 "no_party",
		"/parties/.":                                "no_party",
		"/parties/..":                               "no_party",
		"/parties/%2e%2e":                           "no_party",
		"/parties/Test-World":                       "no_party",
		"/parties/-test":                            "no_party",
		"/parties/test%2Fworld":                     "no_party",
		"/parties/test%20world":                     "no_party",
		"/parties/test world":                       "no_party",
		"/parties/test?world":                       "no_party",
		"/parties/test%0Aworld":                     "no_party",
		"/parties/test\nworld":                      "no_party",
		"/parties/%zz":                              "no_party",
		"/parties/" + strings.Repeat("a", 65):       "no_party",
		"/parties//export-a/portraits/m1":           "no_portrait",
		"/parties/../export-a/portraits/m1":         "no_portrait",
		"/parties/BAD/export-a/portraits/m1":        "no_portrait",
		portraitPath("", "m1"):                      "no_portrait",
		portraitPath("..", "m1"):                    "no_portrait",
		portraitPath("a_b", "m1"):                   "no_portrait",
		portraitPath("a%2Fb", "m1"):                 "no_portrait",
		portraitPath(strings.Repeat("a", 41), "m1"): "no_portrait",
		portraitPath("export-a", ""):                "no_portrait",
		portraitPath("export-a", ".."):              "no_portrait",
		portraitPath("export-a", "m0"):              "no_portrait",
		portraitPath("export-a", "m01"):             "no_portrait",
		portraitPath("export-a", "m13"):             "no_portrait",
		portraitPath("export-a", "m1c5"):            "no_portrait",
		portraitPath("export-a", "m1.jpg"):          "no_portrait",
		portraitPath("export-a", "m1%2F..%2Fm2"):    "no_portrait",
		"/parties/test-world/":                      "not_found",
		"/parties/test-world/export-a":              "not_found",
		"/parties/test-world/export-a/portraits":    "not_found",
		"/parties%2Ftest-world":                     "not_found",
		"//parties":                                 "not_found",
	} {
		checkLambdaResponse(t, ask(http.MethodGet, path, site), http.StatusNotFound, `{"code":"`+code+`"}`)
	}
	for _, path := range []string{"/parties", partyPath, "/parties/BAD", portraitPath("export-a", "m1")} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			response := ask(method, path, site)
			checkLambdaResponse(t, response, http.StatusMethodNotAllowed, `{"code":"method_not_allowed"}`)
			if response.Headers["Allow"] != "GET, HEAD" {
				t.Errorf("%s %s: Allow %q", method, path, response.Headers["Allow"])
			}
		}
	}
	if calls := f.since(); calls != nil {
		t.Errorf("calls %q", calls)
	}
}

// Only a listing turns a refused read into an absence, whatever S3 answers for
// a key that is not there.
func TestPartyAbsence(t *testing.T) {
	for _, missing := range []int{http.StatusForbidden, http.StatusNotFound} {
		f, ask, _ := newParty(t)
		f.missing = missing
		f.objects[currentKey+"-2"] = object("export-a", picture(t, 40), picture(t, 200))
		checkLambdaResponse(t, ask(http.MethodGet, partyPath, site), http.StatusNotFound, `{"code":"no_party"}`)
		checkLambdaResponse(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site), http.StatusNotFound, `{"code":"no_portrait"}`)
		if calls := f.since(); !slices.Equal(calls, []string{readFooter, "LIST " + currentKey, readFooter, "LIST " + currentKey}) {
			t.Errorf("calls %q", calls)
		}

		// The key is there, so the refusal is about something else.
		f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
		f.before = func(call string, _ *http.Request) (*http.Response, error) {
			if strings.HasPrefix(call, "GET "+currentKey) {
				return refuseWith(missing), nil
			}
			return nil, nil
		}
		checkLambdaResponse(t, ask(http.MethodGet, partyPath, site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)

		// Everything is refused, such as for a missing bucket.
		f.before = func(string, *http.Request) (*http.Response, error) { return refuseWith(missing), nil }
		checkLambdaResponse(t, ask(http.MethodGet, partyPath, site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
	}
}

func TestPortraitCacheReadDenied(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		f, ask, _ := newParty(t)
		f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
		key := strings.TrimPrefix(readSmall, "GET ")
		f.objects[key] = smallJPEG(t, 40)
		f.before = func(call string, _ *http.Request) (*http.Response, error) {
			if call == readSmall {
				return refuseWith(code), nil
			}
			return nil, nil
		}
		response := ask(http.MethodGet, portraitPath("export-a", "m1"), site)
		checkLambdaResponse(t, response, http.StatusServiceUnavailable, `{"code":"unavailable"}`)
		if calls := f.since(); !slices.Equal(calls, []string{readFooter, readSmall, "LIST " + key}) {
			t.Errorf("refused cache read caused unexpected S3 calls %q", calls)
		}
	}
}

func TestPartyListRefusesIncompletePage(t *testing.T) {
	f, ask, _ := newParty(t)
	f.before = func(string, *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		fmt.Fprint(w, "<ListBucketResult><IsTruncated>true</IsTruncated><Contents><Key>exports/current/demo</Key></Contents></ListBucketResult>")
		return w.Result(), nil
	}
	checkLambdaResponse(t, ask(http.MethodGet, "/parties", site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
}

func TestPortraitOfAnotherExportOrActor(t *testing.T) {
	f, ask, _ := newParty(t)
	f.objects[currentKey] = object("export-b", picture(t, 40), picture(t, 200))
	for _, export := range []string{"export-a", "EXPORT-B"} {
		f.objects["exports/small/test-world/"+export+"/m1.jpg"] = smallJPEG(t, 90)
		checkLambdaResponse(t, ask(http.MethodGet, portraitPath(export, "m1"), site), http.StatusNotFound, `{"code":"no_portrait"}`)
	}
	// On the sheet without a portrait, and not on the sheet, even with a small copy.
	for _, id := range []string{"m2", "m3", "m1c2"} {
		f.objects["exports/small/test-world/export-b/"+id+".jpg"] = smallJPEG(t, 90)
		checkLambdaResponse(t, ask(http.MethodGet, portraitPath("export-b", id), site), http.StatusNotFound, `{"code":"no_portrait"}`)
	}
	for _, call := range f.since() {
		if call != readFooter {
			t.Errorf("call %q", call)
		}
	}
}

func smallJPEG(t *testing.T, shade uint8) []byte {
	t.Helper()
	small, err := party.RenderPortrait(picture(t, shade))
	if err != nil {
		t.Fatal(err)
	}
	return small
}

// An export replaced or removed at any point of a portrait's read is never
// served, from a small copy or from its original.
func TestExportChangesDuringAPortraitRead(t *testing.T) {
	next := object("export-b", picture(t, 90), picture(t, 91))
	for _, kept := range []bool{true, false} {
		for _, during := range []string{readSmall, readOriginal, keepSmall, confirm} {
			if kept && (during == readOriginal || during == keepSmall) {
				continue
			}
			for _, removed := range []bool{false, true} {
				t.Run(fmt.Sprintf("kept=%t %.4s removed=%t", kept, during, removed), func(t *testing.T) {
					f, ask, _ := newParty(t)
					f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
					if kept {
						f.objects[strings.TrimPrefix(readSmall, "GET ")] = smallJPEG(t, 40)
					}
					changed := false
					f.before = func(call string, _ *http.Request) (*http.Response, error) {
						if strings.HasPrefix(call, during) {
							changed = true
							f.objects[currentKey] = next
							if removed {
								delete(f.objects, currentKey)
							}
						}
						return nil, nil
					}
					checkLambdaResponse(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site), http.StatusNotFound, `{"code":"no_portrait"}`)
					if !changed {
						t.Fatal("the export did not change")
					}
					if small := f.objects[strings.TrimPrefix(keepSmall, "PUT ")]; small != nil && !bytes.Equal(small, smallJPEG(t, 40)) {
						t.Error("kept a small copy of another export's bytes")
					}
					if removed {
						return
					}
					f.before = nil
					if got := shade(t, ask(http.MethodGet, portraitPath("export-b", "m1"), site)); got != 90 {
						t.Errorf("the next export's shade %d", got)
					}
				})
			}
		}
	}
}

// brokenBody fails part-way, as a dropped connection does.
type brokenBody struct{ io.Reader }

func (brokenBody) Close() error { return nil }

func TestPartyFailuresAnswerUnavailable(t *testing.T) {
	faults := map[string]func() (*http.Response, error){
		"500":       func() (*http.Response, error) { return refuseWith(http.StatusInternalServerError), nil },
		"throttled": func() (*http.Response, error) { return refuseWith(http.StatusServiceUnavailable), nil },
		"redirect":  func() (*http.Response, error) { return refuseWith(http.StatusMovedPermanently), nil },
		"no answer": func() (*http.Response, error) { return nil, errors.New("provider detail") },
		"broken body": func() (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: brokenBody{io.MultiReader(strings.NewReader("<List"), errReader{})}}, nil
		},
	}
	for name, fault := range faults {
		for _, test := range []struct{ path, call string }{
			{"/parties", "LIST exports/current/"},
			{partyPath, readFooter},
			{portraitPath("export-a", "m1"), readFooter},
			{portraitPath("export-a", "m1"), readSmall},
			{portraitPath("export-a", "m1"), readOriginal},
			{portraitPath("export-a", "m1"), confirm},
		} {
			if name == "broken body" && test.call == confirm {
				continue // A HEAD has no body.
			}
			t.Run(name+" "+test.path+" "+test.call, func(t *testing.T) {
				f, ask, logs := newParty(t)
				f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
				f.before = func(call string, _ *http.Request) (*http.Response, error) {
					if strings.HasPrefix(call, test.call) {
						return fault()
					}
					return nil, nil
				}
				checkLambdaResponse(t, ask(http.MethodGet, test.path, site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
				if !strings.Contains(logs.String(), `"msg":"party","outcome":"unavailable"`) {
					t.Errorf("logs %s", logs)
				}
			})
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("provider detail") }

func TestInvalidExportAnswersUnavailable(t *testing.T) {
	whole := object("export-a", picture(t, 40), picture(t, 200))
	for name, stored := range map[string][]byte{
		"a byte missing": whole[1:],
		"a byte added":   append([]byte{0}, whole...),
		"footer cut off": whole[:len(whole)-1],
		"no footer":      whole[:len(whole)-65536],
		"spaces":         bytes.Repeat([]byte(" "), 70_000),
	} {
		f, ask, logs := newParty(t)
		f.objects[currentKey] = stored
		for _, path := range []string{partyPath, portraitPath("export-a", "m1")} {
			checkLambdaResponse(t, ask(http.MethodGet, path, site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
		}
		if !strings.Contains(logs.String(), `"outcome":"invalid_export"`) {
			t.Errorf("%s: logs %s", name, logs)
		}
		if calls := f.since(); !slices.Equal(calls, []string{readFooter, readFooter}) {
			t.Errorf("%s: calls %q", name, calls)
		}
	}

	// S3 answers without the ETag or the range that ties the reads together.
	for _, header := range []string{"ETag", "Content-Range"} {
		for _, value := range []string{"", `W/"weak"`, "bare"} {
			f, ask, _ := newParty(t)
			f.before = func(call string, r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				w.Header().Set("ETag", `"tag"`)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(whole))
				response := w.Result()
				response.Header.Set(header, value)
				return response, nil
			}
			checkLambdaResponse(t, ask(http.MethodGet, partyPath, site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
			if calls := f.since(); len(calls) != 1 {
				t.Errorf("calls %q", calls)
			}
		}
	}
}

// Whatever is stored under a small portrait's key, only a valid small JPEG is
// served from it.
func TestInvalidSmallPortraitIsMadeAgain(t *testing.T) {
	small := smallJPEG(t, 90)
	for name, stored := range map[string][]byte{
		"empty":      {},
		"cut off":    small[:len(small)-10],
		"original":   picture(t, 90),
		"with extra": append(slices.Clone(small), "private"...),
		"too large":  append(slices.Clone(small), make([]byte, party.MaxPortraitBytes)...),
	} {
		f, ask, _ := newParty(t)
		f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
		key := strings.TrimPrefix(readSmall, "GET ")
		f.objects[key] = stored
		if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site)); got != 40 {
			t.Errorf("%s: shade %d", name, got)
		}
		if party.ValidatePortrait(f.objects[key]) != nil {
			t.Errorf("%s was not replaced", name)
		}
	}
}

func TestDamagedOriginalIsNoPortrait(t *testing.T) {
	f, ask, logs := newParty(t)
	f.objects[currentKey] = object("export-a", []byte("\x89PNG\r\n\x1a\nprivate"), picture(t, 200))
	checkLambdaResponse(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site), http.StatusNotFound, `{"code":"no_portrait"}`)
	if len(f.objects) != 1 || !strings.Contains(logs.String(), `"outcome":"portrait_unusable"`) {
		t.Errorf("%d objects, logs %s", len(f.objects), logs)
	}
	if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1c1"), site)); got != 200 {
		t.Errorf("companion's shade %d", got)
	}
}

func TestPortraitThatCannotBeKeptIsServed(t *testing.T) {
	f, ask, logs := newParty(t)
	f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
	f.before = func(call string, _ *http.Request) (*http.Response, error) {
		if call == keepSmall {
			return refuseWith(http.StatusForbidden), nil
		}
		return nil, nil
	}
	if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site)); got != 40 {
		t.Errorf("shade %d", got)
	}
	if !strings.Contains(logs.String(), `"outcome":"portrait_not_kept"`) {
		t.Errorf("logs %s", logs)
	}
}

// S3 that never answers can't hold a caller for the 5 seconds it waits.
func TestPartyReadsAreBounded(t *testing.T) {
	for _, test := range []struct {
		path, call string
		took       time.Duration
		code       int
	}{
		{"/parties", "LIST", 4 * time.Second, http.StatusServiceUnavailable},
		{partyPath, readFooter, 4 * time.Second, http.StatusServiceUnavailable},
		{portraitPath("export-a", "m1"), readSmall, 4 * time.Second, http.StatusServiceUnavailable},
		{portraitPath("export-a", "m1"), readOriginal, 4 * time.Second, http.StatusServiceUnavailable},
		{portraitPath("export-a", "m1"), keepSmall, time.Second, http.StatusOK},
		{portraitPath("export-a", "m1"), confirm, 4 * time.Second, http.StatusServiceUnavailable},
	} {
		t.Run(test.path+" "+test.call, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, ask, _ := newParty(t)
				f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
				f.before = func(call string, r *http.Request) (*http.Response, error) {
					if strings.HasPrefix(call, test.call) {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return nil, nil
				}
				start := time.Now()
				response := ask(http.MethodGet, test.path, site)
				if took := time.Since(start); response.StatusCode != test.code || took != test.took {
					t.Errorf("%d after %v", response.StatusCode, took)
				}
			})
		})
	}
}

// A picture that uses up the time is kept anyway, so the next read has it.
func TestSlowPortraitIsReadyNextTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, ask, _ := newParty(t)
		f.objects[currentKey] = object("export-a", picture(t, 40), picture(t, 200))
		// The original arrives late, and the deadline passes during the save.
		f.before = func(call string, r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(call, readOriginal) {
				time.Sleep(partyTimeout - 100*time.Millisecond)
			}
			if call == keepSmall {
				time.Sleep(200 * time.Millisecond)
			}
			return nil, r.Context().Err()
		}
		checkLambdaResponse(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site), http.StatusServiceUnavailable, `{"code":"unavailable"}`)
		f.before = nil
		f.since()
		if got := shade(t, ask(http.MethodGet, portraitPath("export-a", "m1"), site)); got != 40 {
			t.Errorf("shade %d", got)
		}
		if calls := f.since(); !slices.Equal(calls, []string{readFooter, readSmall, confirm}) {
			t.Errorf("calls %q", calls)
		}
	})
}
