#!/bin/sh
set -eu
umask 077
printf '"inspector" "%s"\n' "$DB_PASSWORD" > /tmp/users.txt
cat > /tmp/pool.ini <<EOF
[databases]
inspector = host=db port=5432 dbname=inspector
[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432
auth_type = scram-sha-256
auth_file = /tmp/users.txt
stats_users = inspector
pool_mode = transaction
max_client_conn = 50
default_pool_size = $POOL_SIZE
EOF
exec pgbouncer /tmp/pool.ini
