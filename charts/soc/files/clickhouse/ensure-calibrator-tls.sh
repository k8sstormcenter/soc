#!/bin/sh
# Ensures the dedicated TLS secret honey/dx-calibrator-tls exists with a valid
# certificate and CA bundle without touching ClickHouse or Vizier secrets.
set -eu

NS=honey
SECRET=dx-calibrator-tls
CLUSTER_DOMAIN=${CLUSTER_DOMAIN:-cluster.local}
CA_DAYS=3650
CERT_DAYS=825
MIN_SECONDS=604800

umask 077
dir=$(mktemp -d)
trap 'rm -rf "${dir:?}"' EXIT
trap 'exit 1' INT TERM

if kubectl -n "$NS" get secret "$SECRET" >/dev/null 2>&1; then
  kubectl -n "$NS" get secret "$SECRET" -o jsonpath='{.data.tls\.crt}' | base64 -d > "$dir/tls.crt" 2>/dev/null || true
  kubectl -n "$NS" get secret "$SECRET" -o jsonpath='{.data.tls\.key}' | base64 -d > "$dir/tls.key" 2>/dev/null || true
  kubectl -n "$NS" get secret "$SECRET" -o jsonpath='{.data.ca\.crt}' | base64 -d > "$dir/ca.crt" 2>/dev/null || true
  if [ -s "$dir/tls.crt" ] && [ -s "$dir/tls.key" ] && [ -s "$dir/ca.crt" ] \
    && openssl x509 -in "$dir/tls.crt" -noout -checkend "$MIN_SECONDS" >/dev/null 2>&1 \
    && openssl verify -CAfile "$dir/ca.crt" "$dir/tls.crt" >/dev/null 2>&1; then
    echo "dx-calibrator TLS secret $NS/$SECRET is valid; no changes made"
    exit 0
  fi
  echo "dx-calibrator TLS secret $NS/$SECRET is incomplete, invalid, or expiring soon; regenerating"
fi

cd "$dir"

cat > ca.ext <<EXT
basicConstraints=critical,CA:TRUE,pathlen:0
keyUsage=critical,keyCertSign
subjectKeyIdentifier=hash
EXT

cat > server.ext <<EXT
basicConstraints=CA:FALSE
keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
authorityKeyIdentifier=keyid
subjectAltName=DNS:dx-calibrator.$NS.svc.$CLUSTER_DOMAIN,DNS:dx-calibrator.$NS.svc,DNS:dx-calibrator.$NS,DNS:dx-calibrator
EXT

openssl ecparam -name prime256v1 -genkey -noout -out ca.key
openssl req -new -key ca.key -subj "/CN=dx-calibrator-ca" -out ca.csr
openssl x509 -req -in ca.csr -signkey ca.key -days "$CA_DAYS" -extfile ca.ext -out ca.crt 2>/dev/null

openssl ecparam -name prime256v1 -genkey -noout -out tls.key
openssl req -new -key tls.key -subj "/CN=dx-calibrator.$NS.svc" -out tls.csr
openssl x509 -req -in tls.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
  -days "$CERT_DAYS" -extfile server.ext -out tls.crt 2>/dev/null

rm -f ca.key

kubectl -n "$NS" create secret generic "$SECRET" \
  --from-file=tls.crt=tls.crt \
  --from-file=tls.key=tls.key \
  --from-file=ca.crt=ca.crt \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

echo "dx-calibrator TLS secret $NS/$SECRET updated, valid until $(openssl x509 -in tls.crt -noout -enddate | cut -d= -f2)"

kubectl -n "$NS" rollout restart deployment/dx-calibrator >/dev/null 2>&1 || true
kubectl -n "$NS" rollout restart daemonset/dx-daemon >/dev/null 2>&1 || true
