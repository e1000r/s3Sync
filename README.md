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

# Failure alert
Set KUMA_PUSH_URL in .env to an Uptime Kuma push monitor URL (without the query string).
Every run sends status=up with the summary, or status=down with the error. Configure the
monitor with a heartbeat interval longer than a day (for example 90000 seconds), so Kuma
also alerts when the sync does not run at all. Rebuild after changing .env.

