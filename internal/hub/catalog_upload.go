package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// PutCatalogStage sends raw bytes only to a staging route on the configured
// Hub. It does not accept a URL or headers from the upload response.
func (c *Client) PutCatalogStage(ctx context.Context, collection, objectID, uploadID, path string, body []byte) error {
	if collection != "templates" && collection != "harness-configs" {
		return errors.New("invalid Hub catalog upload collection")
	}
	segments := append([]string{collection, objectID, "files"}, strings.Split(path, "/")...)
	for _, segment := range segments {
		if !validSegment(segment) || strings.ContainsRune(segment, '/') {
			return errors.New("invalid Hub catalog upload path")
		}
	}
	if uploadID == "" {
		return errors.New("missing Hub catalog staging ID")
	}
	target := appendSegments(c.base, segments)
	target.RawQuery = url.Values{"uploadId": {uploadID}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct Hub catalog staging request")
	}
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return requestError(http.MethodPut, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Hub rejected catalog staging (HTTP %d)", resp.StatusCode)
	}
	return nil
}
