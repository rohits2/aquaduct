#!/bin/bash

set -euo pipefail

GIT_ROOT=$(git rev-parse --show-toplevel)
cd "$GIT_ROOT"

echo "Starting tunnel test..."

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
AQUADUCT_CLIENT_REMOTE_PORT=$AQUADUCT_HOST_HTTP_PORT
CURL_ATTEMPTS=10
CURL_DELAY=2 # seconds

# --- Cleanup function ---
cleanup() {
    echo "Cleaning up background processes and containers..."
    kill -TERM "${PYTHON_PID:-}" 2>/dev/null || true
    wait "${PYTHON_PID:-}" 2>/dev/null || true
    docker rm -f aquaduct_client aquaduct_server 2>/dev/null || true
    docker rmi -f aquaduct:test 2>/dev/null || true
    echo "Cleanup complete."
}

trap cleanup EXIT

# --- Step 1: Start Python HTTP server ---
echo "1. Starting Python HTTP server on port $PYTHON_SERVER_PORT..."
python3 -m http.server "$PYTHON_SERVER_PORT" &
PYTHON_PID=$!
echo "Python server PID: $PYTHON_PID"
sleep 2 # Give the server a moment to start
# --- Step 2: Build docker image ---
echo "2. Building docker image..."
docker build -t aquaduct:test .
if [ $? -ne 0 ]; then
    echo "Error: docker build failed."
    exit 1
fi

# --- Step 3: Start aquaduct server (host) in container ---
echo "3. Starting aquaduct server container on control:$AQUADUCT_HOST_CONTROL_PORT http:$AQUADUCT_HOST_HTTP_PORT https:$AQUADUCT_HOST_HTTPS_PORT..."
docker rm -f aquaduct_server 2>/dev/null || true
docker run -d --name aquaduct_server \
  -p ${AQUADUCT_HOST_CONTROL_PORT}:${AQUADUCT_HOST_CONTROL_PORT} \
  -p ${AQUADUCT_HOST_HTTP_PORT}:${AQUADUCT_HOST_HTTP_PORT} \
  -p ${AQUADUCT_HOST_HTTPS_PORT}:${AQUADUCT_HOST_HTTPS_PORT} \
  aquaduct:test host --control-port "${AQUADUCT_HOST_CONTROL_PORT}" --http-port "${AQUADUCT_HOST_HTTP_PORT}" --https-port "${AQUADUCT_HOST_HTTPS_PORT}" --token "test_token"
sleep 2 # Give the server a moment to start

# --- Step 4: Start aquaduct client (tunnel) in container (host network so it can reach local python server) ---
echo "4. Starting aquaduct client container (uses host network to access local python server)..."
docker rm -f aquaduct_client 2>/dev/null || true
docker run -d --name aquaduct_client --network host \
  aquaduct:test tunnel --token "test_token" --host "tcp://localhost:${AQUADUCT_HOST_CONTROL_PORT}" "http://localhost:${AQUADUCT_CLIENT_LOCAL_PORT}" "http://localhost:${AQUADUCT_CLIENT_REMOTE_PORT}"
sleep 2 # Give the client a moment to start
sleep 2 # Give the client a moment to start

# --- Step 5: Verify accessibility ---
echo "5. Verifying accessibility via tunnel (http://localhost:$AQUADUCT_HOST_HTTP_PORT)..."
CURL_OUTPUT=""
for i in $(seq 1 "$CURL_ATTEMPTS"); do
    echo "Attempt $i of $CURL_ATTEMPTS..."
    CURL_OUTPUT=$(curl -s "http://localhost:$AQUADUCT_HOST_HTTP_PORT")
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
