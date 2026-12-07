#!/bin/sh
set -eu
# Runs once in the official PostgreSQL image, against a fresh data volume.
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<'SQL'
\getenv app_password NODERIVO_DB_APP_PASSWORD
\getenv db_name POSTGRES_DB
CREATE ROLE noderivo_app LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD :'app_password';
ALTER DATABASE :"db_name" OWNER TO noderivo_app;
SQL
