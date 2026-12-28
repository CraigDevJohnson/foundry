package party

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	// Each world has one object here: its original portraits, then a footer.
	// The host replaces it whole, so every read sees one export.
	currentPrefix = "exports/current/"
	// Small portraits are kept here for 7 days, as <world>/<export>/<id>.jpg.
	smallPrefix = "exports/small/"
	// keepTimeout bounds saving a small portrait. It has its own time, so a
	// picture that took too long to prepare is ready for the next read.
	keepTimeout = time.Second
)

// The errors a Store returns. None carries a provider error, a key or a name.
var (
	ErrNotFound      = errors.New("no such party or portrait")
	ErrUnavailable   = errors.New("party exports unavailable")
	ErrInvalidExport = errors.New("invalid party export")
)

// Store reads the party exports in one bucket. All fields are required.
type Store struct {
	S3     *s3.Client
	Bucket string
	Log    *slog.Logger
}

// currentExport is one validated read of a world's export object.
type currentExport struct {
	key, etag string
	size      int64
	manifest  *Manifest
	originals map[string]span
}

// Worlds lists the worlds that have a current export.
func (s *Store) Worlds(ctx context.Context) ([]string, error) {
	worlds := []string{}
	pages := s3.NewListObjectsV2Paginator(s.S3, &s3.ListObjectsV2Input{
		Bucket: &s.Bucket, Prefix: aws.String(currentPrefix),
	}, func(options *s3.ListObjectsV2PaginatorOptions) { options.StopOnDuplicateToken = true })
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil || (aws.ToBool(page.IsTruncated) && !pages.HasMorePages()) {
			return nil, ErrUnavailable
		}
		for _, object := range page.Contents {
			if world, ok := strings.CutPrefix(aws.ToString(object.Key), currentPrefix); ok && worldPattern.MatchString(world) {
				worlds = append(worlds, world)
			}
		}
	}
	return worlds, nil
}

// Party returns a world's current party.
func (s *Store) Party(ctx context.Context, world string) (*Manifest, error) {
	export, err := s.current(ctx, world)
	if err != nil {
		return nil, err
	}
	return export.manifest, nil
}

// Portrait returns the small JPEG of one actor in a world's current export. It
// reads the export first and confirms it is still current last, so a small
// portrait kept for a replaced export is never returned.
func (s *Store) Portrait(ctx context.Context, world, exportID, id string) ([]byte, error) {
	if !exportPattern.MatchString(exportID) || !portraitPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	export, err := s.current(ctx, world)
	if err != nil {
		return nil, err
	}
	original, listed := export.originals[id]
	if export.manifest.Export != exportID || !listed {
		return nil, ErrNotFound
	}

	smallKey := smallPrefix + world + "/" + exportID + "/" + id + ".jpg"
	small, err := s.kept(ctx, smallKey)
	if err == nil && small == nil {
		small, err = s.prepare(ctx, export, original, smallKey)
	}
	if err != nil {
		return nil, err
	}
	if _, err := s.S3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: &export.key, IfMatch: &export.etag}); err != nil {
		return nil, s.currentError(ctx, export.key, err)
	}
	return small, nil
}

// current reads and validates the footer of a world's export.
func (s *Store) current(ctx context.Context, world string) (*currentExport, error) {
	if !worldPattern.MatchString(world) {
		return nil, ErrNotFound
	}
	export := &currentExport{key: currentPrefix + world}
	out, err := s.S3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.Bucket, Key: &export.key, Range: aws.String(fmt.Sprintf("bytes=-%d", footerBytes)),
	})
	if err != nil {
		return nil, s.currentError(ctx, export.key, err)
	}
	data, err := readBody(out.Body, footerBytes)
	if err != nil {
		return nil, err
	}
	export.manifest, export.originals, export.size, err = parseFooter(data)
	if err != nil {
		return nil, err
	}
	export.etag = aws.ToString(out.ETag)
	quoted := len(export.etag) > 2 && strings.HasPrefix(export.etag, `"`) && strings.HasSuffix(export.etag, `"`)
	if !quoted || aws.ToString(out.ContentRange) != contentRange(span{export.size - footerBytes, export.size - 1}, export.size) {
		return nil, ErrInvalidExport
	}
	return export, nil
}

// kept returns nil only for a confirmed cache miss or a damaged JPEG.
func (s *Store) kept(ctx context.Context, key string) ([]byte, error) {
	out, err := s.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key})
	if err != nil {
		if s.absent(ctx, key, httpStatus(err)) {
			return nil, nil
		}
		return nil, ErrUnavailable
	}
	small, err := readBody(out.Body, MaxPortraitBytes)
	if err != nil {
		return nil, err
	}
	if ValidatePortrait(small) != nil {
		return nil, nil
	}
	return small, nil
}

// prepare makes a small portrait from its original and keeps it under key.
func (s *Store) prepare(ctx context.Context, export *currentExport, part span, key string) ([]byte, error) {
	out, err := s.S3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.Bucket, Key: &export.key, IfMatch: &export.etag,
		Range: aws.String(fmt.Sprintf("bytes=%d-%d", part.first, part.last)),
	})
	if err != nil {
		return nil, s.currentError(ctx, export.key, err)
	}
	length := part.last - part.first + 1
	original, err := readBody(out.Body, length)
	if err != nil {
		return nil, err
	}
	if int64(len(original)) != length || aws.ToString(out.ContentRange) != contentRange(part, export.size) {
		return nil, ErrUnavailable
	}
	small, err := RenderPortrait(original)
	if err != nil || ValidatePortrait(small) != nil {
		s.Log.Warn("party", "outcome", "portrait_unusable")
		return nil, ErrNotFound
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepTimeout)
	defer cancel()
	if _, err := s.S3.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.Bucket, Key: &key, Body: bytes.NewReader(small), ContentType: aws.String("image/jpeg"),
	}); err != nil {
		s.Log.Warn("party", "outcome", "portrait_not_kept")
	}
	return small, nil
}

func (s *Store) currentError(ctx context.Context, key string, err error) error {
	code := httpStatus(err)
	if code == http.StatusPreconditionFailed || s.absent(ctx, key, code) {
		return ErrNotFound
	}
	return ErrUnavailable
}

// With prefix-limited ListBucket a missing key can give 403, and a missing
// bucket can give 404. The exact key sorts before longer keys with its prefix.
func (s *Store) absent(ctx context.Context, key string, code int) bool {
	if code != http.StatusForbidden && code != http.StatusNotFound {
		return false
	}
	page, err := s.S3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: &s.Bucket, Prefix: &key, MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return false
	}
	if len(page.Contents) == 0 {
		return !aws.ToBool(page.IsTruncated)
	}
	first := aws.ToString(page.Contents[0].Key)
	return first != key && strings.HasPrefix(first, key)
}

// readBody reads a body, stopping one byte past limit so that the caller's
// check of the length or content refuses a longer one.
func readBody(body io.ReadCloser, limit int64) ([]byte, error) {
	defer body.Close()
	data := bytes.NewBuffer(make([]byte, 0, limit+bytes.MinRead))
	if _, err := data.ReadFrom(io.LimitReader(body, limit+1)); err != nil {
		return nil, ErrUnavailable
	}
	return data.Bytes(), nil
}

func contentRange(part span, size int64) string {
	return fmt.Sprintf("bytes %d-%d/%d", part.first, part.last, size)
}

// httpStatus is the status of an answer S3 refused a call with, or 0.
func httpStatus(err error) int {
	var refused *smithyhttp.ResponseError
	if errors.As(err, &refused) {
		return refused.HTTPStatusCode()
	}
	return 0
}
