#!/bin/sh
# Ensures the certificates for ClickHouse's TLS port and for its certificate
# logins exist:
#   clickhouse/forensic-soc-db-tls   tls.crt tls.key ca.crt   the server's
# and one client certificate for each user that installation.yaml defines with
# ssl_certificates/common_name and ELSEWHERE does not name, in the Secret that
# PLACES names for it. A client logs in as the ClickHouse user named by its
# certificate's CN.
#
# One authority signs all of them and its key is not kept, so nothing in the
# cluster can issue a further login. They are therefore made together: when a
# Secret is missing, or the server's certificate ends within
# CH_TLS_RENEW_DAYS, all are made anew and the pods that hold the old ones are
# restarted. Otherwise a run changes nothing.
#
# A set from another authority is left as it is: when the server's Secret
# exists and this script did not make it, nothing is changed. A new set would
# end every login that authority has signed.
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
# Where each user's certificate goes: user:namespace:Secret. A user of
# installation.yaml without a line here stops the run, and so does a line
# without its user.
PLACES="
forensic_analyst:pl:clickhouse-client-tls
ingest_writer:pl:adaptive-export-clickhouse-tls
dx_reader:honey:dx-clickhouse-tls
"
# Certificate users whose certificate another authority issues. This script
# makes none for them.
ELSEWHERE="provisioner"
DAYS=${CH_TLS_DAYS:-365}
RENEW_DAYS=${CH_TLS_RENEW_DAYS:-30}
CLUSTER_DOMAIN=${CLUSTER_DOMAIN:-cluster.local}
# The user's key and its CN are the same name, so that the two cannot drift.
NAMED=$(sed -n 's|^ *\([A-Za-z_][A-Za-z0-9_]*\)/ssl_certificates/common_name: *\1 *$|\1|p' \
  "$(dirname "$0")/installation.yaml")
USERS=$(for user in $NAMED; do
  case " $ELSEWHERE " in *" $user "*) ;; *) echo "$user";; esac
done)
CERT_LINES=$(grep -c '^ *[A-Za-z_][A-Za-z0-9_]*/ssl_certificates/common_name:' "$(dirname "$0")/installation.yaml" || true)

number() { case "$1" in ''|*[!0-9]*) return 1;; esac; }
fail() { echo "ERROR: $*" >&2; exit 1; }
number "$DAYS" && [ "$DAYS" -ge 2 ] && [ "$DAYS" -le 397 ] \
  || fail "CH_TLS_DAYS=$DAYS, want 2..397"
number "$RENEW_DAYS" && [ "$RENEW_DAYS" -ge 1 ] && [ "$RENEW_DAYS" -lt "$DAYS" ] \
  || fail "CH_TLS_RENEW_DAYS=$RENEW_DAYS, want 1..$((DAYS - 1))"
[ -n "$USERS" ] || fail "installation.yaml names no certificate user"
[ "$(echo "$NAMED" | wc -l)" -eq "$CERT_LINES" ] \
  || fail "installation.yaml has a certificate user whose CN is not its name"

place() { echo "$PLACES" | sed -n "s|^$1:\(.*\)\$|\1|p"; }
for user in $USERS; do
  [ -n "$(place "$user")" ] || fail "no Secret is named for the certificate of user $user"
done
for line in $PLACES; do
  echo "$USERS" | grep -qx "${line%%:*}" || fail "installation.yaml has no certificate user ${line%%:*}"
done

has() { kubectl -n "$1" get secret "$2" >/dev/null 2>&1; }
had_pl_tls=false
has pl clickhouse-client-tls && had_pl_tls=true
had_pl_ch_secret=false
has pl pl-clickhouse-secrets && had_pl_ch_secret=true
restart_vizier_if_present() {
  for wl in daemonset/vizier-pem deployment/kelvin deployment/vizier-query-broker; do
    kubectl -n pl get "$wl" >/dev/null 2>&1 && kubectl -n pl rollout restart "$wl" >/dev/null || true
  done
}
ensure_ch_secret() {
  kubectl -n pl create secret generic pl-clickhouse-secrets \
    --from-literal=clickhouse-dsn="clickhouse://forensic_analyst@clickhouse-$CHI.$CH_NS.svc.$CLUSTER_DOMAIN:9440/forensic_db" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  if ! $had_pl_ch_secret; then
    had_pl_ch_secret=true
    restart_vizier_if_present
  fi
}

OWN="CN=$CHI certificates"
if has "$CH_NS" "$SERVER"; then
  authority=$(kubectl -n "$CH_NS" get secret "$SERVER" -o jsonpath='{.data.ca\.crt}' | base64 -d \
    | openssl x509 -noout -subject -nameopt RFC2253 2>/dev/null | sed 's/^subject= *//')
  if [ "$authority" != "$OWN" ]; then
    echo "ClickHouse certificates: $CH_NS/$SERVER is from another authority and is left as it is"
    for user in $USERS; do
      spot=$(place "$user")
      has "${spot%%:*}" "${spot#*:}" \
        || echo "  missing: Secret ${spot%%:*}/${spot#*:} with a client certificate of that authority for CN $user"
    done
    ensure_ch_secret
    exit 0
  fi
fi

kubectl create namespace "$CH_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
for user in $USERS; do
  spot=$(place "$user")
  kubectl create namespace "${spot%%:*}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
done

renewal=false
if has "$CH_NS" "$SERVER"; then
  renewal=true
  complete=true
  for user in $USERS; do
    spot=$(place "$user")
    has "${spot%%:*}" "${spot#*:}" || complete=false
  done
  if $complete \
    && kubectl -n "$CH_NS" get secret "$SERVER" -o jsonpath='{.data.tls\.crt}' | base64 -d \
    | openssl x509 -noout -checkend $((RENEW_DAYS * 86400)) >/dev/null 2>&1; then
    ensure_ch_secret
    exit 0
  fi
  echo "ClickHouse certificates: one is missing or ends within $RENEW_DAYS days, making all anew"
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
cat > dx.ext <<EXT
basicConstraints=CA:FALSE
keyUsage=digitalSignature
extendedKeyUsage=clientAuth,serverAuth
authorityKeyIdentifier=keyid
subjectAltName=DNS:dx-daemon.honey.svc.$CLUSTER_DOMAIN,DNS:dx-daemon.honey.svc,DNS:localhost,IP:127.0.0.1
EXT

key() { openssl ecparam -name prime256v1 -genkey -noout -out "$1"; }
key ca.key
openssl req -new -key ca.key -subj "/$OWN" -out ca.csr
openssl x509 -req -in ca.csr -signkey ca.key -days "$DAYS" -extfile ca.ext -out ca.crt 2>/dev/null
leaf() { # name of the pair, CN, extensions
  key "$1.key"
  openssl req -new -key "$1.key" -subj "/CN=$2" -out "$1.csr"
  openssl x509 -req -in "$1.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
    -days "$DAYS" -extfile "$3" -out "$1.crt" 2>/dev/null
}
leaf server "$svc.$CH_NS.svc.$CLUSTER_DOMAIN" server.ext
for user in $USERS; do
  ext=client.ext
  [ "$user" = dx_reader ] && ext=dx.ext
  leaf "$user" "$user" "$ext"
done
rm -f ca.key

put() { # namespace, Secret, name of the pair
  kubectl -n "$1" create secret generic "$2" \
    --from-file=tls.crt="$3.crt" --from-file=tls.key="$3.key" --from-file=ca.crt=ca.crt \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}
put "$CH_NS" "$SERVER" server
for user in $USERS; do
  spot=$(place "$user")
  put "${spot%%:*}" "${spot#*:}" "$user"
done
ensure_ch_secret
if $renewal || ! $had_pl_tls; then
  restart_vizier_if_present
fi
echo "ClickHouse certificates made for the server and $(echo $USERS | sed 's/ /, /g'), valid until $(openssl x509 -in server.crt -noout -enddate | cut -d= -f2)"

# The server reads its certificate only at a start. On a first run there is
# nothing to restart: it gets its certificate mount with the installation that
# follows. The export, dx and the Vizier read theirs at every connection.
if $renewal; then
  kubectl -n "$CH_NS" delete pod -l "clickhouse.altinity.com/chi=$CHI" --ignore-not-found >/dev/null
  echo "ClickHouse restarted with the new certificate"
fi
