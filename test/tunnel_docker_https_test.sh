#!/bin/bash
#
# test/tunnel_docker_https_test.sh
# Description: Docker-based HTTPS tunnel integration test. Builds the Docker image, runs server and client containers,
# mounts generated self-signed certs into the client, and verifies HTTPS access through the tunnel.

set -euo pipefail

GIT_ROOT=$(git rev-parse --show-toplevel)
cd "$GIT_ROOT"

echo "Starting tunnel docker https test..."

# Function to get a random available port
get_random_port() {
    python3 -c 'import socket; s=socket.socket(socket.AF_INET, socket.SOCK_STREAM); s.bind(("", 0)); print(s.getsockname()[1]); s.close()'
}

# --- Configuration ---
PYTHON_SERVER_PORT=$(get_random_port)
AQUADUCT_HOST_CONTROL_PORT=$(get_random_port)
AQUADUCT_HOST_HTTP_PORT=$(get_random_port)
AQUADUCT_HOST_HTTPS_PORT=$(get_random_port)

AQUADUCT_CLIENT_LOCAL_PORT=$PYTHON_SERVER_PORT
AQUADUCT_CLIENT_REMOTE_PORT=$AQUADUCT_HOST_HTTPS_PORT
CURL_ATTEMPTS=10
CURL_DELAY=1 # seconds

CERT_FILE="$GIT_ROOT/test/server.crt"
KEY_FILE="$GIT_ROOT/test/server.key"

# --- Cleanup function ---
cleanup() {
    echo "Cleaning up background processes, containers and files..."
    kill -TERM "${PYTHON_PID:-}" 2>/dev/null || true
    wait "${PYTHON_PID:-}" 2>/dev/null || true
    docker rm -f aquaduct_client aquaduct_server 2>/dev/null || true
    docker rmi -f aquaduct:test 2>/dev/null || true
    rm -f "$CERT_FILE" "$KEY_FILE"
    echo "Cleanup complete."
}

trap cleanup EXIT

# --- Step 1: Generate self-signed certificate and key ---
echo "1. Generating self-signed certificate and key..."
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$KEY_FILE" -out "$CERT_FILE" -days 365 -subj "/CN=localhost" > /dev/null 2>&1
if [ $? -ne 0 ]; then
    echo "Error: Failed to generate self-signed certificate and key."
    exit 1
fi

# --- Step 2: Start Python HTTP server ---
echo "2. Starting Python HTTP server on port $PYTHON_SERVER_PORT..."
python3 -m http.server "$PYTHON_SERVER_PORT" &
PYTHON_PID=$!
echo "Python server PID: $PYTHON_PID"
sleep 2 # Give the server a moment to start

# --- Step 3: Build docker image ---
echo "3. Building docker image..."
docker build -t aquaduct:test .
if [ $? -ne 0 ]; then
    echo "Error: docker build failed."
    exit 1
fi

# --- Step 4: Start aquaduct server (host) in container ---
echo "4. Starting aquaduct server container on control:$AQUADUCT_HOST_CONTROL_PORT http:$AQUADUCT_HOST_HTTP_PORT https:$AQUADUCT_HOST_HTTPS_PORT..."
docker rm -f aquaduct_server 2>/dev/null || true
docker run -d --name aquaduct_server \
  -p ${AQUADUCT_HOST_CONTROL_PORT}:${AQUADUCT_HOST_CONTROL_PORT} \
  -p ${AQUADUCT_HOST_HTTP_PORT}:${AQUADUCT_HOST_HTTP_PORT} \
  -p ${AQUADUCT_HOST_HTTPS_PORT}:${AQUADUCT_HOST_HTTPS_PORT} \
  aquaduct:test host --control-port "${AQUADUCT_HOST_CONTROL_PORT}" --http-port "${AQUADUCT_HOST_HTTP_PORT}" --https-port "${AQUADUCT_HOST_HTTPS_PORT}" --token "test_token_https"
sleep 2 # Give the server a moment to start

# --- Step 5: Start aquaduct client (tunnel) in container (host network + mount certs) ---
echo "5. Starting aquaduct client container (uses host network to access local python server) ..."
docker rm -f aquaduct_client 2>/dev/null || true
docker run -d --name aquaduct_client --network host \
  -v "$CERT_FILE":/tmp/server.crt -v "$KEY_FILE":/tmp/server.key \
  aquaduct:test tunnel \
    --token "test_token_https" \
    --host "tcp://localhost:${AQUADUCT_HOST_CONTROL_PORT}" \
    --cert-path /tmp/server.crt \
    --key-path /tmp/server.key \
    "http://localhost:${AQUADUCT_CLIENT_LOCAL_PORT}" \
    "https://localhost:${AQUADUCT_CLIENT_REMOTE_PORT}"
sleep 2 # Give the client a moment to start

# --- Step 6: Verify accessibility ---
echo "6. Verifying accessibility via tunnel (https://localhost:$AQUADUCT_HOST_HTTPS_PORT)..."
CURL_OUTPUT=""
for i in $(seq 1 "$CURL_ATTEMPTS"); do
    echo "Attempt $i of $CURL_ATTEMPTS..."
    # Use -k for insecure SSL as it's a self-signed cert
    CURL_OUTPUT=$(curl -k -s "https://localhost:$AQUADUCT_HOST_HTTPS_PORT" || true)
    if echo "$CURL_OUTPUT" | grep -q "<title>Directory listing for /</title>"; then
        echo "Success: Python HTTP server content found via tunnel!"
        exit 0
    fi
    sleep "$CURL_DELAY"
done

echo "Error: Failed to access Python HTTP server via tunnel after $CURL_ATTEMPTS attempts."
echo "Last curl output:"
echo "$CURL_OUTPUT"
exit 1