package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func newClient(prefix string) (*minio.Client, string) {
	bucket := os.Getenv(prefix + "_BUCKET")
	endpoint := os.Getenv(prefix + "_ENDPOINT")
	accessKey := os.Getenv(prefix + "_ACCESS_KEY")
	secretKey := os.Getenv(prefix + "_SECRET_KEY")
	if bucket == "" || endpoint == "" || accessKey == "" || secretKey == "" {
		log.Fatalf("❌ Missing required %s_* environment variables", prefix)
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Region: os.Getenv(prefix + "_REGION"),
		Secure: os.Getenv(prefix+"_USE_SSL") != "false",
	})
	if err != nil {
		log.Fatalf("❌ Failed to create %s MinIO client: %v", prefix, err)
	}
	return client, bucket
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

func main() {
	if err := godotenv.Load("/app/.env"); err != nil {
		log.Fatal("❌ Failed to load .env file")
	}

	ctx := context.Background()
	remoteClient, remoteBucket := newClient("REMOTE")
	localClient, localBucket := newClient("LOCAL")

	// Compare the two listings instead of asking for each object: behind
	// Cloudflare the per-object check (HEAD) can fail, and everything was
	// downloaded again every day.
	remoteObjects, err := listObjects(ctx, remoteClient, remoteBucket)
	if err != nil {
		log.Fatalf("❌ Failed to list remote bucket: %v", err)
	}
	localObjects, err := listObjects(ctx, localClient, localBucket)
	if err != nil {
		log.Fatalf("❌ Failed to list local bucket: %v", err)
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
	log.Printf("Done: %d copied, %d up to date, %d failed", copied, upToDate, failed)
	if failed > 0 {
		os.Exit(1)
	}
}
