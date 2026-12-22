#!/bin/sh
set -eu
psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" <<'SQL'
\getenv app_password APP_PASSWORD
CREATE ROLE tomato LOGIN PASSWORD :'app_password';
ALTER DATABASE tomato OWNER TO tomato;
SQL
