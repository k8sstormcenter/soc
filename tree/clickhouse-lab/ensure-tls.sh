#!/bin/sh
# Ensures the certificates for ClickHouse's https port and for the export's
# certificate login exist:
#   clickhouse/forensic-soc-db-tls        tls.crt tls.key ca.crt  the server's
#   aedx/adaptive-export-clickhouse-tls   tls.crt tls.key ca.crt  the export's
# The export logs in as the ClickHouse user named by its certificate's CN. The
# name is read from installation.yaml, where the user is defined.
#
# One authority signs both and its key is not kept, so nothing in the cluster
# can issue a further login. The pair is therefore made together: when either
# Secret is missing, or the server's certificate ends within
# CH_TLS_RENEW_DAYS, both are made anew and the pods that hold the old ones
# are restarted. Otherwise a run changes nothing.
#
# Keys are written to a private temporary directory that is removed on exit.
#
# Settings (environment):
#   CH_TLS_DAYS        validity in days, 2..397           default 365
#   CH_TLS_RENEW_DAYS  made anew this many days before
#                      the end, 1..CH_TLS_DAYS-1          default 30
#   CLUSTER_DOMAIN     the cluster's DNS domain           default cluster.local
set -eu
CH_NS=clickhouse
CHI=forensic-soc-db
SERVER=forensic-soc-db-tls
NS=aedx
CLIENT=adaptive-export-clickhouse-tls
DAYS=${CH_TLS_DAYS:-365}
RENEW_DAYS=${CH_TLS_RENEW_DAYS:-30}
CLUSTER_DOMAIN=${CLUSTER_DOMAIN:-cluster.local}
CH_USER=$(sed -n 's|^ *adaptive_export/ssl_certificates/common_name: *\([A-Za-z_][A-Za-z0-9_]*\) *$|\1|p' \
  "$(dirname "$0")/installation.yaml")

number() { case "$1" in ''|*[!0-9]*) return 1;; esac; }
number "$DAYS" && [ "$DAYS" -ge 2 ] && [ "$DAYS" -le 397 ] \
  || { echo "ERROR: CH_TLS_DAYS=$DAYS, want 2..397" >&2; exit 1; }
number "$RENEW_DAYS" && [ "$RENEW_DAYS" -ge 1 ] && [ "$RENEW_DAYS" -lt "$DAYS" ] \
  || { echo "ERROR: CH_TLS_RENEW_DAYS=$RENEW_DAYS, want 1..$((DAYS - 1))" >&2; exit 1; }
[ -n "$CH_USER" ] \
  || { echo "ERROR: installation.yaml names no certificate user for the export" >&2; exit 1; }

has() { kubectl -n "$1" get secret "$2" >/dev/null 2>&1; }

for ns in "$CH_NS" "$NS"; do
  kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
done

renewal=false
if has "$CH_NS" "$SERVER"; then
  renewal=true
  if has "$NS" "$CLIENT" \
    && kubectl -n "$CH_NS" get secret "$SERVER" -o jsonpath='{.data.tls\.crt}' | base64 -d \
    | openssl x509 -noout -checkend $((RENEW_DAYS * 86400)) >/dev/null 2>&1; then
    exit 0
  fi
  echo "ClickHouse certificates: one is missing or ends within $RENEW_DAYS days, making both anew"
fi

umask 077
dir=$(mktemp -d)
trap 'rm -rf "${dir:?}"' EXIT
trap 'exit 1' INT TERM
cd "$dir"

svc="clickhouse-$CHI"
cat > ca.ext <<EXT
basicConstraints=critical,CA:TRUE,pathlen:0
keyUsage=critical,keyCertSign
subjectKeyIdentifier=hash
EXT
cat > server.ext <<EXT
basicConstraints=CA:FALSE
keyUsage=digitalSignature
extendedKeyUsage=serverAuth
authorityKeyIdentifier=keyid
subjectAltName=DNS:$svc,DNS:$svc.$CH_NS,DNS:$svc.$CH_NS.svc,DNS:$svc.$CH_NS.svc.$CLUSTER_DOMAIN,DNS:*.$CH_NS.svc.$CLUSTER_DOMAIN
EXT
cat > client.ext <<EXT
basicConstraints=CA:FALSE
keyUsage=digitalSignature
extendedKeyUsage=clientAuth
authorityKeyIdentifier=keyid
EXT

key() { openssl ecparam -name prime256v1 -genkey -noout -out "$1"; }
key ca.key
openssl req -new -key ca.key -subj "/CN=$CHI certificates" -out ca.csr
openssl x509 -req -in ca.csr -signkey ca.key -days "$DAYS" -extfile ca.ext -out ca.crt 2>/dev/null
leaf() { # name of the pair, CN, extensions
  key "$1.key"
  openssl req -new -key "$1.key" -subj "/CN=$2" -out "$1.csr"
  openssl x509 -req -in "$1.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
    -days "$DAYS" -extfile "$3" -out "$1.crt" 2>/dev/null
}
leaf server "$svc.$CH_NS.svc.$CLUSTER_DOMAIN" server.ext
leaf client "$CH_USER" client.ext
rm -f ca.key

put() { # namespace, Secret, name of the pair
  kubectl -n "$1" create secret generic "$2" \
    --from-file=tls.crt="$3.crt" --from-file=tls.key="$3.key" --from-file=ca.crt=ca.crt \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
put "$CH_NS" "$SERVER" server
put "$NS" "$CLIENT" client
echo "ClickHouse certificates made, valid until $(openssl x509 -in server.crt -noout -enddate | cut -d= -f2)"

# A pod that started with the old pair reads the new one only at a start. On a
# first run there is nothing to restart: the server gets its certificate mount
# with the installation that follows.
if $renewal; then
  kubectl -n "$CH_NS" delete pod -l "clickhouse.altinity.com/chi=$CHI" --ignore-not-found >/dev/null
  echo "ClickHouse restarted with the new certificate"
  if kubectl -n "$NS" get deployment adaptive-export >/dev/null 2>&1; then
    kubectl -n "$NS" rollout restart deployment adaptive-export >/dev/null
    echo "the export restarted with the new certificate"
  fi
fi
