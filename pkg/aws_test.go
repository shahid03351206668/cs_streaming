package aws_services

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tasksy/config"
	"tasksy/pkg/logger"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// fakeS3 behaves like S3 on the one point that matters here: a PUT without a
// Content-Length is refused with 411.
func fakeS3(t *testing.T) (*S3Client, *int) {
	t.Helper()
	if logger.Log == nil {
		logger.InitLogger()
	}
	stored := new(int)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		if r.ContentLength < 0 && r.Header.Get("X-Amz-Decoded-Content-Length") == "" {
			w.WriteHeader(http.StatusLengthRequired)
			w.Write([]byte(`<Error><Code>MissingContentLength</Code></Error>`))
			return
		}
		*stored = int(n)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	cfg, err := awsconfig.LoadDefaultConfig(context.Background(), awsconfig.WithRegion("eu-north-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("a", "b", "")),
		awsconfig.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(srv.URL); o.UsePathStyle = true })
	app := &config.Config{}
	app.AWS.BucketName, app.AWS.Region = "bucket", "eu-north-1"
	return &S3Client{client: client, appConfig: app}, stored
}

func TestUploadFileAcceptsPlainStreams(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 5000)
	for name, body := range map[string]io.Reader{
		"seekable":    bytes.NewReader(data),
		"LimitReader": io.LimitReader(bytes.NewReader(data), 1<<20),
		"pipe-like":   io.MultiReader(bytes.NewReader(data)),
	} {
		c, stored := fakeS3(t)
		url, key, err := c.UploadFile(body, "photo.png", "image/png", "", "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if *stored != len(data) && *stored != len(data)+44 { // 44 = trailing checksum framing
			t.Errorf("%s: server stored %d bytes, want %d", name, *stored, len(data))
		}
		if !strings.HasPrefix(url, "https://bucket.s3.eu-north-1.amazonaws.com/files/") || !strings.HasSuffix(key, "_photo.png") {
			t.Errorf("%s: url=%s key=%s", name, url, key)
		}
	}
}

func TestUploadFileToBucketAcceptsPlainStreams(t *testing.T) {
	c, _ := fakeS3(t)
	if _, _, err := c.UploadFileToBucket(io.LimitReader(bytes.NewReader([]byte("hello video")), 100), "a b.mp4", "video/mp4", "bucket"); err != nil {
		t.Fatal(err)
	}
}
