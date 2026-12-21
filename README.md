# s3Sync
Sync S3 files from a remote server to a local S3 server (like MiniO)

# Sync files from one MiniO to another MiniO with CRON tab

# See logs from container
docker compose logs -f s3sync

# Check CRON
Inside the container:
crontab -l

# Check CRON Logs
Inside the container:
cat /var/log/s3sync.log

grep CRON /var/log/syslog

# How it works
Runs every day at 03:00 (America/Sao_Paulo). Lists both buckets and copies only what is missing or changed.
Nothing is ever deleted from the local bucket. Exits with code 1 if anything failed; the last log line is the summary.

# After changing .env
The .env file is copied into the image, so restarting is not enough:

docker compose up -d --build

# Run now
docker exec s3sync /app/s3sync_minio
