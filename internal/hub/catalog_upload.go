package hub

import (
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
	resp, err := c.PutFile(ctx, segments, url.Values{"uploadId": {uploadID}}, body)
	if resp.StatusCode != 0 && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Hub rejected catalog staging (HTTP %d)", resp.StatusCode)
	}
	return err
}
