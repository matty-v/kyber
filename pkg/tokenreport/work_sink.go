package tokenreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/matty-v/kyber/pkg/activity"
)

// postWorkSnapshot delivers a snapshot to the status sidecar. A sidecar (or
// control plane behind it) that predates the optional subagent counts rejects
// unknown fields with 400; the snapshot is then resent once without them, so a
// newer runtime image never makes an older platform lose the totals.
func postWorkSnapshot(ctx context.Context, client *http.Client, sidecarURL string, snapshot activity.Snapshot) error {
	err := postWorkSnapshotOnce(ctx, client, sidecarURL, snapshot)
	if errors.Is(err, errWorkSnapshotRejected) && (snapshot.ForegroundSubagents != nil || snapshot.BackgroundSubagents != nil) {
		return postWorkSnapshotOnce(ctx, client, sidecarURL, snapshot.WithoutSubagents())
	}
	return err
}

var errWorkSnapshotRejected = errors.New("work inventory rejected as malformed")

func postWorkSnapshotOnce(ctx context.Context, client *http.Client, sidecarURL string, snapshot activity.Snapshot) error {
	if sidecarURL == "" {
		sidecarURL = "http://127.0.0.1:8091"
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(sidecarURL, "/")+"/work-inventory", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("work inventory sidecar unavailable")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusBadRequest {
		return errWorkSnapshotRejected
	}
	if resp.StatusCode != 204 {
		return errors.New("work inventory not accepted")
	}
	return nil
}
