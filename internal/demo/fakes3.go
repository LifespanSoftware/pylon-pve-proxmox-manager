package demo

import (
	"net/http/httptest"
	"strings"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

// StartS3 runs an in-memory S3 server with one bucket and returns host:port.
// Data is lost when Pylon exits.
func StartS3(bucket string) (string, error) {
	be := s3mem.New()
	if err := be.CreateBucket(bucket); err != nil {
		return "", err
	}
	srv := httptest.NewServer(gofakes3.New(be).Server())
	return strings.TrimPrefix(srv.URL, "http://"), nil
}
