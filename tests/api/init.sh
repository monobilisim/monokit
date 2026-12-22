#!/bin/sh
set -e

sudo mkdir -p /etc/mono

sudo systemctl stop 'postgresql*' || true
sudo apt remove -y postgresql || true

docker rm -f postgres >/dev/null 2>&1 || true
docker run -d --name postgres -p 5432:5432 -e POSTGRES_PASSWORD=test -e POSTGRES_DB=postgres -e POSTGRES_USER=postgres postgres:alpine

pg_ready=0
for _ in $(seq 1 30); do
    if docker exec postgres pg_isready -h 127.0.0.1 -U postgres -d postgres >/dev/null 2>&1; then
        pg_ready=1
        break
    fi
    sleep 1
done
if [ "$pg_ready" -ne 1 ]; then
    docker logs postgres
    exit 1
fi

cat <<EOF | sudo tee /etc/mono/server.yml
postgres:
    host: localhost
    port: 5432
    user: postgres
    password: test
    dbname: postgres
EOF

cat <<EOF | sudo tee /etc/mono/client.yml
url: http://localhost:9989
EOF

nohup ./bin/monokit server >/tmp/monokit-server.log 2>&1 </dev/null &
SERVER_PID=$!

for _ in $(seq 1 30); do
    if curl -sfL http://localhost:9989/swagger/index.html >/dev/null 2>&1; then
        exit 0
    fi
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
        cat /tmp/monokit-server.log
        exit 1
    fi
    sleep 1
done

cat /tmp/monokit-server.log
exit 1

