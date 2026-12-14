#!/usr/bin/env bash
# shellcheck source-path=SCRIPTDIR
set -e

# setting up colors
BLU='\033[0;34m'
GRN='\033[0;32m'
RED='\033[0;31m'
NOC='\033[0m' # No Color
echo_info() {
    printf '\n%b%s%b' "${BLU}" "$1" "${NOC}"
}
echo_step() {
    printf '\n%b>>>>>>> %s%b\n' "${BLU}" "$1" "${NOC}"
}
echo_sub_step() {
    printf '\n%b>>> %s%b\n' "${BLU}" "$1" "${NOC}"
}

echo_step_completed() {
    printf '%b [✔]%b' "${GRN}" "${NOC}"
}

echo_success() {
    printf '\n%b%s%b\n' "${GRN}" "$1" "${NOC}"
}
echo_error() {
    printf '\n%b%s%b' "${RED}" "$1" "${NOC}"
    exit 1
}

# wait_engine_ready waits for a single-replica StatefulSet in the default namespace.
# The cleanup trap deletes the kind cluster, so on timeout it dumps the pod state before failing.
wait_engine_ready() {
    local sts="$1" timeout="$2"
    if ! "${KUBECTL}" rollout status "statefulset/${sts}" --timeout="${timeout}"; then
        "${KUBECTL}" describe pod "${sts}-0" || true
        "${KUBECTL}" logs "${sts}-0" --all-containers --tail=200 || true
        "${KUBECTL}" logs "${sts}-0" --all-containers --previous --tail=200 || true
        "${KUBECTL}" get events --sort-by=.lastTimestamp || true
        echo_error "StatefulSet ${sts} did not become ready within ${timeout}"
    fi
}

# ------------------------------
scriptdir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
projectdir="$(cd "${scriptdir}/../.." && pwd)"

# get the build environment variables from the special build.vars target in the main makefile
eval "$(make --no-print-directory -C "${projectdir}" build.vars)"

# ------------------------------

K8S_CLUSTER="${KIND_CLUSTER_NAME:-${BUILD_REGISTRY}-inttests}"

PACKAGE_NAME="provider-sql"
MARIADB_ROOT_PW=$(openssl rand -base64 32)
MARIADB_TEST_PW=$(openssl rand -base64 32)

skipcleanup="${skipcleanup:-false}"

# Remove generated private keys even when retaining the test cluster for debugging.
POSTGRES_TLS_DIR=""
cleanup_postgres_tls_files() {
  if [[ -n "${POSTGRES_TLS_DIR}" ]]; then
    rm -rf "${POSTGRES_TLS_DIR}"
  fi
}

# cleanup on exit
if [ "$skipcleanup" != true ]; then
  function cleanup {
    echo_step "Cleaning up..."
    cleanup_postgres_tls_files
    export KUBECONFIG=
    cleanup_cluster
  }

  trap cleanup EXIT
else
  trap cleanup_postgres_tls_files EXIT
fi

# Global variable to control API type
API_TYPE="cluster"

source "${scriptdir}/postgresdb_functions.sh"
source "${scriptdir}/mssqldb_functions.sh"

integration_tests_end() {
  if [ "$skipcleanup" != true ]; then
    echo_step "--- CLEAN-UP ---"
    cleanup_provider
  fi
  echo_success " All integration tests succeeded!"
}

setup_cluster() {
  local node_image="kindest/node:${KIND_NODE_IMAGE_TAG}"
  echo_step "creating k8s cluster using kind ${KIND_VERSION} and node image ${node_image}"

  "${KIND}" create cluster --name="${K8S_CLUSTER}" --wait=5m --image="${node_image}"
}

cleanup_cluster() {
  "${KIND}" delete cluster --name="${K8S_CLUSTER}"
}

setup_crossplane() {
  local channel="${CROSSPLANE_HELM_CHANNEL:-stable}"
  echo_step "installing crossplane from ${channel} channel"

  "${HELM}" repo add crossplane-channel "https://charts.crossplane.io/${channel}/" --force-update

  local chart_version="${CROSSPLANE_HELM_CHART_VERSION:-}"
  if [ -z "${chart_version}" ]; then
    chart_version="$("${HELM}" search repo crossplane-channel/crossplane | awk 'FNR == 2 {print $2}')"
  fi
  echo_info "using crossplane version ${chart_version}"
  echo

  # Disable the default ManagedResourceActivationPolicy that activates all resources,
  # so we can test safe-start with selective activation policies.
  "${HELM}" install crossplane --namespace crossplane-system --create-namespace \
    crossplane-channel/crossplane \
    --version "${chart_version}" --wait --set 'provider.defaultActivations={}'
}

setup_provider() {
  echo_sub_step "applying ManagedResourceActivationPolicy to disable cluster-wide MSSQL"
  "${KUBECTL}" apply -f "${projectdir}/examples/activation-policy-no-cluster-mssql.yaml"

  echo_step "deploying provider via local.xpkg.deploy"
  make -C "${projectdir}" "local.xpkg.deploy.provider.${PACKAGE_NAME}" KIND_CLUSTER_NAME="${K8S_CLUSTER}"

  echo_step "waiting for provider to be installed"
  "${KUBECTL}" wait "provider.pkg.crossplane.io/${PACKAGE_NAME}" --for=condition=healthy --timeout=60s

  # MRD activation is one-way: a rerun on a cluster kept with skipcleanup=true
  # still has the CRDs, so the safe-start checks would fail there.
  safe_start_checks=true
  if "${KUBECTL}" get crd databases.mssql.sql.crossplane.io >/dev/null 2>&1; then
    echo_warn "cluster-wide MSSQL CRDs left by a previous run; skipping safe-start checks"
    safe_start_checks=false
    provider_started=$(date +%s)
    return
  fi

  echo_step "verifying cluster-wide MSSQL CRDs are NOT installed"
  if "${KUBECTL}" get crd databases.mssql.sql.crossplane.io 2>/dev/null; then
    echo_error "cluster-wide MSSQL Database CRD should not be installed"
  fi
  if "${KUBECTL}" get crd grants.mssql.sql.crossplane.io 2>/dev/null; then
    echo_error "cluster-wide MSSQL Grant CRD should not be installed"
  fi
  if "${KUBECTL}" get crd users.mssql.sql.crossplane.io 2>/dev/null; then
    echo_error "cluster-wide MSSQL User CRD should not be installed"
  fi
  echo_step_completed

  echo_step "verifying namespaced MSSQL CRDs ARE installed"
  "${KUBECTL}" get crd databases.mssql.sql.m.crossplane.io || echo_error "namespaced MSSQL Database CRD should be installed"
  "${KUBECTL}" get crd grants.mssql.sql.m.crossplane.io || echo_error "namespaced MSSQL Grant CRD should be installed"
  "${KUBECTL}" get crd users.mssql.sql.m.crossplane.io || echo_error "namespaced MSSQL User CRD should be installed"
  echo_step_completed

  provider_started=$(date +%s)
}

# An ungated provider exits when its cache sync times out (120s) on a missing CRD,
# so any restart means safe start did not hold.
assert_provider_not_restarted() {
  echo_step "verifying the provider never restarted"
  restarts=$("${KUBECTL}" -n crossplane-system get pods -l "pkg.crossplane.io/provider=${PACKAGE_NAME}" \
    -o jsonpath='{.items[*].status.containerStatuses[*].restartCount}')
  [[ -n "${restarts}" ]] || echo_error "no provider pods found"
  for r in ${restarts}; do
    [[ "${r}" == 0 ]] || echo_error "provider restarted (restartCount: ${restarts})"
  done
  echo_step_completed
}

cleanup_provider() {
  echo_step "uninstalling provider"

  "${KUBECTL}" delete provider.pkg.crossplane.io "${PACKAGE_NAME}"
  "${KUBECTL}" delete deploymentruntimeconfig.pkg.crossplane.io "runtimeconfig-${PACKAGE_NAME}"
  "${KUBECTL}" delete managedresourceactivationpolicy.apiextensions.crossplane.io disable-cluster-mssql --ignore-not-found=true
  "${KUBECTL}" delete managedresourceactivationpolicy.apiextensions.crossplane.io enable-cluster-mssql --ignore-not-found=true

  echo_step "waiting for provider pods to be deleted"
  timeout=60
  current=0
  step=3
  while [[ $("${KUBECTL}" get providerrevision.pkg.crossplane.io -o name | wc -l | tr -d '[:space:]') != "0" ]]; do
    echo "waiting another $step seconds"
    current=$((current + step))
    if [[ $current -ge $timeout ]]; then
      echo_error "timeout of ${timeout}s has been reached"
    fi
    sleep $step;
  done
}

setup_tls_certs() {
  certdir="$(mktemp -d)"
  echo_step "generating CA key and certificate"
  openssl genrsa -out "${certdir}/ca-key.pem" 2048
  openssl req -new -x509 -key "${certdir}/ca-key.pem" -out "${certdir}/ca-cert.pem" -days 365 -subj "/CN=CA"

  echo_step "generating server key and certificate"
  openssl genrsa -out "${certdir}/server-key.pem" 2048
  openssl req -new -key "${certdir}/server-key.pem" -out "${certdir}/server-req.pem" -subj "/CN=mariadb.default.svc.cluster.local"
  openssl x509 -req -in "${certdir}/server-req.pem" -CA "${certdir}/ca-cert.pem" -CAkey "${certdir}/ca-key.pem" -CAcreateserial -out "${certdir}/server-cert.pem" -days 365

  echo_step "generating client key and certificate"
  openssl genrsa -out "${certdir}/client-key.pem" 2048
  openssl req -new -key "${certdir}/client-key.pem" -out "${certdir}/client-req.pem" -subj "/CN=client"
  openssl x509 -req -in "${certdir}/client-req.pem" -CA "${certdir}/ca-cert.pem" -CAkey "${certdir}/ca-key.pem" -CAcreateserial -out "${certdir}/client-cert.pem" -days 365

  echo_step "creating secret for the TLS certificates and keys"
  "${KUBECTL}" create secret generic mariadb-server-tls \
      --from-file="${certdir}/ca-cert.pem" \
      --from-file="${certdir}/server-cert.pem" \
      --from-file="${certdir}/server-key.pem"

  echo_step "creating secret for the client TLS certificates and keys"
  "${KUBECTL}" create secret generic mariadb-client-tls \
      --from-file="${certdir}/ca-cert.pem" \
      --from-file="${certdir}/client-cert.pem" \
      --from-file="${certdir}/client-key.pem"
}

cleanup_tls_certs() {
  echo_step "cleaning up TLS certificate files and secrets"
  rm -rf "${certdir}"
  "${KUBECTL}" delete secret mariadb-server-tls
  "${KUBECTL}" delete secret mariadb-client-tls
}

setup_provider_config_no_tls() {
  echo_step "creating ProviderConfig with no TLS ${API_TYPE}"
  "${KUBECTL}" apply -f "${scriptdir}/mariadb.providerconfig.notls.${API_TYPE}.yaml"
}

setup_provider_config_tls() {
  echo_step "creating ProviderConfig with TLS ${API_TYPE}"
  "${KUBECTL}" apply -f "${scriptdir}/mariadb.providerconfig.tls.${API_TYPE}.yaml"
}

cleanup_provider_config() {
  echo_step "cleaning up ProviderConfig"
  "${KUBECTL}" delete "providerconfig.mysql.sql.${APIGROUP_SUFFIX}crossplane.io" default
}

setup_mariadb_no_tls() {
  echo_step "installing MariaDB with no TLS"
  "${KUBECTL}" create secret generic mariadb-creds \
      --from-literal username="root" \
      --from-literal password="${MARIADB_ROOT_PW}" \
      --from-literal endpoint="mariadb.default.svc.cluster.local" \
      --from-literal port="3306"

  # shellcheck disable=SC2016
  MARIADB_VERSION="${MARIADB_VERSION:-12}" envsubst '${MARIADB_VERSION}' < "${scriptdir}/mariadb.server.yaml" | "${KUBECTL}" apply -f -

  echo_step "Waiting for MariaDB to be ready"
  wait_engine_ready mariadb 120s
}

setup_mariadb_tls() {
  echo_step "installing MariaDB with TLS"
  "${KUBECTL}" create secret generic mariadb-creds \
      --from-literal username="test" \
      --from-literal password="${MARIADB_TEST_PW}" \
      --from-literal endpoint="mariadb.default.svc.cluster.local" \
      --from-literal port="3306" \
      --from-file="${certdir}/ca-cert.pem" \
      --from-file="${certdir}/client-cert.pem" \
      --from-file="${certdir}/client-key.pem"

  # Create init script ConfigMap
  "${KUBECTL}" create configmap mariadb-init-script --from-literal=init.sql="
    CREATE USER 'test'@'%' IDENTIFIED BY '${MARIADB_TEST_PW}' REQUIRE X509;
    GRANT ALL PRIVILEGES ON *.* TO 'test'@'%' WITH GRANT OPTION;
    FLUSH PRIVILEGES;
  "

  # Deploy MariaDB using official mariadb image with TLS
  # shellcheck disable=SC2016
  MARIADB_VERSION="${MARIADB_VERSION:-12}" envsubst '${MARIADB_VERSION}' < "${scriptdir}/mariadb.tls.server.yaml" | "${KUBECTL}" apply -f -

  echo_step "Waiting for MariaDB to be ready"
  wait_engine_ready mariadb 120s
}

cleanup_mariadb() {
  echo_step "uninstalling MariaDB"
  "${KUBECTL}" delete statefulset mariadb -n default
  "${KUBECTL}" delete service mariadb -n default
  "${KUBECTL}" delete configmap mariadb-init-script -n default --ignore-not-found=true
  "${KUBECTL}" delete secret mariadb-creds
}

# Runs SQL as root inside the MariaDB pod. The password expands in the pod, the SQL is passed as $1.
mariadb_query() {
  # shellcheck disable=SC2016
  "${KUBECTL}" exec mariadb-0 -- bash -c 'mariadb -uroot -p"${MARIADB_ROOT_PASSWORD}" -N -e "$1"' _ "$1"
}

# Prints a column of information_schema.schemata for example-db.
example_db_schema_field() {
  mariadb_query "SELECT $1 FROM information_schema.schemata WHERE schema_name = 'example-db'" | tr -d '[:space:]'
}

test_create_database() {
  echo_step "test creating MySQL Database resource"
  "${KUBECTL}" apply -f "${EXAMPLES}/mysql/database.yaml"

  echo_info "check if is ready"
  "${KUBECTL}" wait --timeout 2m --for condition=Ready -f "${EXAMPLES}/mysql/database.yaml"
  echo_step_completed
}

test_database_charset() {
  echo_step "test database has correct charset and collation"

  local charset collation
  charset=$(example_db_schema_field default_character_set_name)
  collation=$(example_db_schema_field default_collation_name)

  echo_info "charset=${charset}, collation=${collation}"

  if [ "${charset}" != "utf8mb4" ]; then
    echo_error "expected charset utf8mb4 but got ${charset}"
  fi
  if [ "${collation}" != "utf8mb4_bin" ]; then
    echo_error "expected collation utf8mb4_bin but got ${collation}"
  fi
  echo_step_completed
}

test_update_database_charset() {
  echo_step "test updating MySQL Database charset and collation"

  # Patch the database to use a different collation
  "${KUBECTL}" patch "database.mysql.sql.${APIGROUP_SUFFIX}crossplane.io" example-db --type merge \
    -p '{"spec":{"forProvider":{"defaultCollation":"utf8mb4_general_ci"}}}'

  # Wait for the controller to reconcile the change
  sleep 15

  echo_info "check if collation was updated in MariaDB"
  local collation
  collation=$(example_db_schema_field default_collation_name)

  echo_info "collation=${collation}"

  if [ "${collation}" != "utf8mb4_general_ci" ]; then
    echo_error "expected collation utf8mb4_general_ci after update but got ${collation}"
  fi
  echo_step_completed

  # Restore original collation for subsequent tests
  "${KUBECTL}" patch "database.mysql.sql.${APIGROUP_SUFFIX}crossplane.io" example-db --type merge \
    -p '{"spec":{"forProvider":{"defaultCollation":"utf8mb4_bin"}}}'
  sleep 10
}

test_remove_database_charset() {
  echo_step "test removing charset/collation from spec leaves database unchanged"

  # Remove charset and collation from the spec (set forProvider to only have empty fields)
  "${KUBECTL}" patch "database.mysql.sql.${APIGROUP_SUFFIX}crossplane.io" example-db --type json \
    -p '[{"op":"remove","path":"/spec/forProvider/defaultCharacterSet"},{"op":"remove","path":"/spec/forProvider/defaultCollation"}]'

  # Wait for the controller to reconcile -- late init should re-populate the fields
  sleep 15

  echo_info "check database resource is still Ready"
  "${KUBECTL}" wait --timeout 30s --for condition=Ready "database.mysql.sql.${APIGROUP_SUFFIX}crossplane.io/example-db"
  echo_step_completed

  echo_info "check charset/collation unchanged in MariaDB"
  local charset collation
  charset=$(example_db_schema_field default_character_set_name)
  collation=$(example_db_schema_field default_collation_name)

  echo_info "charset=${charset}, collation=${collation}"

  if [ "${charset}" != "utf8mb4" ]; then
    echo_error "expected charset utf8mb4 after field removal but got ${charset}"
  fi
  if [ "${collation}" != "utf8mb4_bin" ]; then
    echo_error "expected collation utf8mb4_bin after field removal but got ${collation}"
  fi
  echo_step_completed
}

test_create_user() {
  echo_step "test creating MySQL User resource"
  local user_pw="asdf1234"
  "${KUBECTL}" create secret generic example-pw --from-literal password="${user_pw}" --save-config
  "${KUBECTL}" apply -f "${EXAMPLES}/mysql/user.yaml"

  echo_info "check if is ready"
  "${KUBECTL}" wait --timeout 2m --for condition=Ready -f "${EXAMPLES}/mysql/user.yaml"
  echo_step_completed

  echo_info "check if connection secret exists"
  local pw
  pw=$("${KUBECTL}" get secret example-connection-secret -ojsonpath='{.data.password}' | base64 --decode)
  [ "${pw}" == "${user_pw}" ]
  echo_step_completed
}

test_update_user_password() {
  echo_step "test updating MySQL User password"
  local user_pw="newpassword"
  "${KUBECTL}" create secret generic example-pw --from-literal password="${user_pw}" --dry-run=client --save-config -oyaml | \
    "${KUBECTL}" apply -f -

  # trigger reconcile
  "${KUBECTL}" annotate -f "${EXAMPLES}/mysql/user.yaml" reconcile=now

  sleep 3

  echo_info "check if connection secret has been updated"
  local pw
  pw=$("${KUBECTL}" get secret example-connection-secret -ojsonpath='{.data.password}' | base64 --decode)
  [ "${pw}" == "${user_pw}" ]
  echo_step_completed
}

test_create_grant() {
  echo_step "test creating MySQL Grant resource"
  # shellcheck disable=SC2016 # backticks are MariaDB identifier quotes
  mariadb_query 'CREATE TABLE `example-db`.`example-table` (id INT, status VARCHAR(50), updated_at TIMESTAMP);'

  "${KUBECTL}" apply -f "${EXAMPLES}/mysql/grant_database.yaml"
  "${KUBECTL}" apply -f "${EXAMPLES}/mysql/grant_table.yaml"

  echo_info "check if is ready"
  "${KUBECTL}" wait --timeout 2m --for condition=Ready -f "${EXAMPLES}/mysql/grant_database.yaml"
  "${KUBECTL}" wait --timeout 2m --for condition=Ready -f "${EXAMPLES}/mysql/grant_table.yaml"
  echo_step_completed
}

mariadb_exec() {
  "${KUBECTL}" exec mariadb-0 -- bash -c \
    'mariadb -uroot -p"${MARIADB_ROOT_PASSWORD}" -N -e "$1"' -- "$1"
}

test_role_membership() {
  echo_step "test MySQL Grant role membership"
  mariadb_exec "CREATE ROLE reporting_reader; CREATE ROLE unrelated_reader;
    GRANT unrelated_reader TO 'example-user'@'%' WITH ADMIN OPTION;"
  local provider_user="root"
  if [[ "${TLS}" == "true" ]]; then
    provider_user="test"
  fi
  mariadb_exec "GRANT reporting_reader TO '${provider_user}'@'%' WITH ADMIN OPTION;"

  local grants_before
  grants_before=$(mariadb_exec "SHOW GRANTS FOR 'example-user'@'%';" | sort)
  local membership_query="SELECT COUNT(*) FROM mysql.roles_mapping
    WHERE \`Role\` = 'reporting_reader' AND \`User\` = 'example-user' AND \`Host\` = '%';"

  "${KUBECTL}" apply -f ${projectdir}/examples/${API_TYPE}/mysql/grant_member_of.yaml
  "${KUBECTL}" wait --timeout 2m --for condition=Ready -f ${projectdir}/examples/${API_TYPE}/mysql/grant_member_of.yaml
  [[ $(mariadb_exec "${membership_query}") == "1" ]]

  echo_info "check that membership and privileges cannot be combined"
  local admission_error
  if admission_error=$("${KUBECTL}" patch --dry-run=server --type merge \
      -f ${projectdir}/examples/${API_TYPE}/mysql/grant_member_of.yaml \
      -p '{"spec":{"forProvider":{"privileges":["SELECT"]}}}' 2>&1); then
    echo_error "expected memberOf and privileges to be rejected"
  fi
  if [[ "${admission_error}" != *"specify either memberOf or privileges"* ]]; then
    echo_error "unexpected admission error: ${admission_error}"
  fi
  echo_step_completed

  echo_info "check if reconciliation restores a revoked membership"
  mariadb_exec "REVOKE reporting_reader FROM 'example-user'@'%';"
  "${KUBECTL}" annotate -f ${projectdir}/examples/${API_TYPE}/mysql/grant_member_of.yaml reconcile=role-membership --overwrite
  for _ in $(seq 1 30); do
    if [[ $(mariadb_exec "${membership_query}") == "1" ]]; then
      break
    fi
    sleep 2
  done
  [[ $(mariadb_exec "${membership_query}") == "1" ]]

  echo_info "check if deletion removes only the managed membership"
  "${KUBECTL}" delete --timeout 2m -f ${projectdir}/examples/${API_TYPE}/mysql/grant_member_of.yaml
  [[ $(mariadb_exec "${membership_query}") == "0" ]]
  local grants_after
  grants_after=$(mariadb_exec "SHOW GRANTS FOR 'example-user'@'%';" | sort)
  [[ "${grants_before}" == "${grants_after}" ]]

  mariadb_exec "DROP ROLE reporting_reader; DROP ROLE unrelated_reader;"
  echo_step_completed
}

test_all() {
  test_create_database
  test_database_charset
  test_update_database_charset
  test_remove_database_charset
  test_create_user
  test_update_user_password
  test_create_grant
  test_role_membership
}

cleanup_test_resources() {
  echo_step "cleaning up test resources"
  "${KUBECTL}" delete -f "${EXAMPLES}/mysql/grant_database.yaml"
  "${KUBECTL}" delete -f "${EXAMPLES}/mysql/grant_table.yaml"
  "${KUBECTL}" delete -f "${EXAMPLES}/mysql/database.yaml"
  "${KUBECTL}" delete -f "${EXAMPLES}/mysql/user.yaml"
  "${KUBECTL}" delete secret example-pw
}

# ENGINE selects which database engine suite to run: all (default), mysql, postgresql or mssql.
ENGINE="${ENGINE:-all}"
case "${ENGINE}" in
  all|mysql|postgresql|mssql) ;;
  *) echo_error "Invalid ENGINE='${ENGINE}'. Expected one of: all, mysql, postgresql, mssql." ;;
esac

engine_selected() {
  [[ "${ENGINE}" == "all" || "${ENGINE}" == "$1" ]]
}

# reuse a cluster kept by a previous run with skipcleanup=true
if "${KIND}" get clusters | grep -qx "${K8S_CLUSTER}"; then
  echo_step "reusing existing k8s cluster ${K8S_CLUSTER}"
  "${KIND}" export kubeconfig --name="${K8S_CLUSTER}"
else
  setup_cluster
  setup_crossplane
fi
setup_provider

if [ "${QUICK_TEST:-}" == "true" ]; then
  echo_success "Quick test passed: provider is healthy and running."
  exit 0
fi

integration_tests_mariadb() {
  if [[ "${TLS}" == "true" ]]; then
    setup_tls_certs
    setup_mariadb_tls
    setup_provider_config_tls
  else
    setup_mariadb_no_tls
    setup_provider_config_no_tls
  fi

  test_all

  cleanup_test_resources
  cleanup_provider_config
  cleanup_mariadb

  if [[ "${TLS}" == "true" ]]; then
    cleanup_tls_certs
  fi
}

run_test() {
  APIGROUP_SUFFIX=""
  if [ "${API_TYPE}" == "namespaced" ]; then
    APIGROUP_SUFFIX="m."
  fi

  EXAMPLES="${projectdir}/examples/${API_TYPE}"
  local testmain="$1"

  echo_step "--- TESTING $testmain $API_TYPE WITH TLS=$TLS ---"
  start=$(date +%s)

  "$testmain"

  duration=$(( $(date +%s) - start ))
  echo_step "--- TESTING $testmain DONE IN ${duration}s ---"
}

if engine_selected mysql; then
  TLS=true API_TYPE="namespaced" run_test integration_tests_mariadb
  TLS=false API_TYPE="cluster" run_test integration_tests_mariadb
fi

if engine_selected postgresql; then
  TLS=false API_TYPE="cluster" run_test integration_tests_postgres
  TLS=false API_TYPE="namespaced" run_test integration_tests_postgres
  TLS=true API_TYPE="cluster" run_test integration_tests_postgres
  TLS=true API_TYPE="namespaced" run_test integration_tests_postgres
fi

# no TLS=false variant - MSSQL uses built-in encryption
if engine_selected mssql; then
  # Enable cluster-wide MSSQL CRDs before running cluster MSSQL tests.
  # The initial activation policy excludes them to test safe-start.
  # Hold the CRDs back past the 120s cache-sync timeout.
  # A provider without safe start exits then
  # and restarts, and assert_provider_not_restarted catches it; if we activated sooner, an ungated
  # provider would pass too.
  # The extra 30s covers the manager starting before provider_started is set,
  # and the time the restart takes to show up in restartCount.
  # We only sleep for what is left: in a full run, the MySQL and PostgreSQL tests already take longer than that.
  held=$(( $(date +%s) - provider_started ))
  if [[ "${safe_start_checks}" == true ]] && (( held < 150 )); then
    echo_step "holding back cluster-wide MSSQL CRDs for another $(( 150 - held ))s"
    sleep $(( 150 - held ))
  fi
  assert_provider_not_restarted

  echo_step "creating activation policy to enable cluster-wide MSSQL"
  "${KUBECTL}" apply -f - <<EOF
apiVersion: apiextensions.crossplane.io/v1alpha1
kind: ManagedResourceActivationPolicy
metadata:
  name: enable-cluster-mssql
spec:
  activate:
  - "*.mssql.sql.crossplane.io"
EOF

  echo_step "waiting for cluster-wide MSSQL CRDs to be installed"
  crds=(databases.mssql.sql.crossplane.io grants.mssql.sql.crossplane.io users.mssql.sql.crossplane.io)
  # One CRD per call: with several names, --for=create returns as soon as any of them exists.
  for crd in "${crds[@]}"; do
    "${KUBECTL}" wait --for=create --timeout=60s "crd/${crd}"
    "${KUBECTL}" wait --for=condition=Established --timeout=60s "crd/${crd}"
  done
  echo_step_completed

  TLS=true API_TYPE="cluster" run_test integration_tests_mssql
  TLS=true API_TYPE="namespaced" run_test integration_tests_mssql
fi

assert_provider_not_restarted
integration_tests_end
