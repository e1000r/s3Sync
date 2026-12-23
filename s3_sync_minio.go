package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func newClient(prefix string) (*minio.Client, string, error) {
	bucket := os.Getenv(prefix + "_BUCKET")
	endpoint := os.Getenv(prefix + "_ENDPOINT")
	accessKey := os.Getenv(prefix + "_ACCESS_KEY")
	secretKey := os.Getenv(prefix + "_SECRET_KEY")
	if bucket == "" || endpoint == "" || accessKey == "" || secretKey == "" {
		return nil, "", fmt.Errorf("missing required %s_* environment variables", prefix)
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Region: os.Getenv(prefix + "_REGION"),
		Secure: os.Getenv(prefix+"_USE_SSL") != "false",
	})
	if err != nil {
		return nil, "", fmt.Errorf("failed to create %s MinIO client: %w", prefix, err)
	}
	return client, bucket, nil
}

// Lists the whole bucket. A partial listing is an error: it would hide objects.
func listObjects(ctx context.Context, client *minio.Client, bucket string) (map[string]minio.ObjectInfo, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	objects := map[string]minio.ObjectInfo{}
	for object := range client.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true}) {
		if object.Err != nil {
			return nil, object.Err
		}
		objects[object.Key] = object
	}
	return objects, nil
}

func copyObject(ctx context.Context, remote, local *minio.Client, remoteBucket, localBucket string, object minio.ObjectInfo) error {
	body, err := remote.GetObject(ctx, remoteBucket, object.Key, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer body.Close()

	// Read directly, without body.Stat(): that is a HEAD, which Cloudflare breaks.
	data, err := io.ReadAll(body)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if int64(len(data)) != object.Size {
		return fmt.Errorf("download: got %d bytes, expected %d", len(data), object.Size)
	}
	if _, err := local.PutObject(ctx, localBucket, object.Key, bytes.NewReader(data), object.Size, minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	return nil
}

// The ETag is the content MD5, except for multipart uploads ("...-N"), where the
// two sides may differ for the same content: then the date decides.
func isUpToDate(remote, local minio.ObjectInfo) bool {
	if remote.Size != local.Size {
		return false
	}
	if remote.ETag == local.ETag {
		return true
	}
	multipart := strings.Contains(remote.ETag, "-") || strings.Contains(local.ETag, "-")
	return multipart && !remote.LastModified.After(local.LastModified)
}

// Tells Uptime Kuma how the run went (push monitor). Optional: without
// KUMA_PUSH_URL nothing is sent. If no push arrives, Kuma alerts too.
func notifyKuma(ok bool, message string) {
	pushURL := os.Getenv("KUMA_PUSH_URL")
	if pushURL == "" {
		return
	}
	// Never log the URL: its token lets anyone send heartbeats.
	u, err := url.Parse(pushURL)
	if err != nil {
		log.Print("⚠️ Invalid KUMA_PUSH_URL")
		return
	}
	status := "up"
	if !ok {
		status = "down"
	}
	// Replaces the status/msg/ping that Kuma puts in the URL it shows.
	q := url.Values{}
	q.Set("status", status)
	// Long errors would make the URL too big and the alert would be refused.
	if r := []rune(message); len(r) > 250 {
		message = string(r[:250]) + "…"
	}
	q.Set("msg", message)
	u.RawQuery = q.Encode()

	// Do not follow redirects: a login page would look like a success.
	client := http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(u.String())
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		log.Printf("⚠️ Failed to notify Kuma: %v", err)
		return
	}
	defer resp.Body.Close()
	var answer struct {
		Ok  bool   `json:"ok"`
		Msg string `json:"msg"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&answer) != nil || !answer.Ok {
		log.Printf("⚠️ Kuma did not accept the heartbeat (HTTP %d) %s", resp.StatusCode, answer.Msg)
	}
}

func fail(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	notifyKuma(false, message)
	log.Printf("❌ %s", message)
	os.Exit(1)
}

func main() {
	if err := godotenv.Load("/app/.env"); err != nil {
		fail("Failed to load .env file")
	}

	ctx := context.Background()
	remoteClient, remoteBucket, err := newClient("REMOTE")
	if err != nil {
		fail("%v", err)
	}
	localClient, localBucket, err := newClient("LOCAL")
	if err != nil {
		fail("%v", err)
	}

	// Compare the two listings instead of asking for each object: behind
	// Cloudflare the per-object check (HEAD) can fail, and everything was
	// downloaded again every day.
	remoteObjects, err := listObjects(ctx, remoteClient, remoteBucket)
	if err != nil {
		fail("Failed to list remote bucket: %v", err)
	}
	localObjects, err := listObjects(ctx, localClient, localBucket)
	if err != nil {
		fail("Failed to list local bucket: %v", err)
	}

	copied, upToDate, failed := 0, 0, 0
	for key, object := range remoteObjects {
		existing, exists := localObjects[key]
		if exists && isUpToDate(object, existing) {
			upToDate++
			continue
		}
		if err := copyObject(ctx, remoteClient, localClient, remoteBucket, localBucket, object); err != nil {
			log.Printf("❌ Failed to sync %s: %v", key, err)
			failed++
			continue
		}
		log.Printf("Synced: %s", key)
		copied++
	}

	// Nothing is ever deleted from the local bucket.
	summary := fmt.Sprintf("Done: %d copied, %d up to date, %d failed", copied, upToDate, failed)
	if failed > 0 {
		fail("%s", summary)
	}
	notifyKuma(true, summary)
	log.Print(summary)
}
