#!/bin/bash
# Checks network-namespace on a Mac with System Integrity Protection on, which CI's Macs can't: SIP
# strips DYLD_ variables from programs under /bin and /usr/bin, and the library that gives a
# namespace its localhost has to put itself back into their children.
#
# Steps, on your own Mac (not a shared one):
#
#   1. Install the Xcode Command Line Tools, Node and Go: xcode-select --install; brew install node go
#   2. Add the loopback aliases:                         sudo scripts/macos-loopback-aliases.sh
#   3. From the repository's root, run:                  scripts/macos-check.sh
#
# It builds network-namespace from this checkout, runs each check in namespaces of its own, which
# it deletes when it's done, and prints PASS or FAIL for each, with a summary to paste back. It
# exits 1 if any check fails. It changes nothing else: it doesn't touch your namespaces, and needs
# no root.
set -u

port_a=39101
port_b=39102
name_a=macos-check-a
name_b=macos-check-b
passed=0
failed=0
work=$(mktemp -d /tmp/macos-check.XXXXXX)
bin=$work/network-namespace

pass() {
	echo "PASS  $1"
	passed=$((passed + 1))
}

fail() {
	echo "FAIL  $1${2:+: $2}"
	failed=$((failed + 1))
}

check() {
	local name=$1 want=$2 got=$3
	if [ "$got" = "$want" ]; then pass "$name"; else fail "$name" "got '$got', want '$want'"; fi
}

cleanup() {
	"$bin" delete "$name_a" "$name_b" >/dev/null 2>&1
	rm -rf "$work"
}

fetch() {
	curl -s -m 3 "$1" 2>/dev/null
}

wait_for() {
	local url=$1 want=$2 i
	for i in $(seq 1 50); do
		[ "$(fetch "$url")" = "$want" ] && return 0
		sleep 0.2
	done
	return 1
}

if [ "$(uname)" != Darwin ]; then
	echo "$0: this is for macOS" >&2
	exit 2
fi

for program in cc go node npm curl; do
	if ! command -v "$program" >/dev/null; then
		echo "$0: needs $program (see the steps at the top of this script)" >&2
		exit 2
	fi
done

trap cleanup EXIT

echo "macOS $(sw_vers -productVersion) on $(uname -m); $(csrutil status)"
echo "node: $(command -v node) ($(codesign -dv "$(command -v node)" 2>&1 | grep -o 'flags=[^ ]*' || echo unsigned))"
echo

go build -o "$bin" . || exit 2

cat >"$work/server.js" <<'JS'
require("http").createServer((q, s) => s.end(process.env.NETWORK_NAMESPACE)).listen(3000)
JS
cat >"$work/serve" <<'JS'
#!/usr/bin/env node
require("http").createServer((q, s) => s.end(process.env.NETWORK_NAMESPACE)).listen(3000)
JS
chmod +x "$work/serve"
cat >"$work/package.json" <<JSON
{"name": "check", "version": "1.0.0", "scripts": {"dev": "node $work/server.js"}}
JSON
fetch_js='fetch("http://localhost:3000/").then(r => r.text()).then(console.log)'

for name in "$name_a" "$name_b"; do
	"$bin" delete "$name" >/dev/null 2>&1
	if ! "$bin" create "$name" >/dev/null; then
		fail "create $name"
		exit 1
	fi
done

"$bin" route "$name_a" from-host --internal-port 3000 --external-port "$port_a" >/dev/null
"$bin" route "$name_b" from-host --internal-port 3000 --external-port "$port_b" >/dev/null

(cd "$work" && "$bin" exec "$name_a" -- npm run --silent dev >/dev/null 2>&1) &
(cd "$work" && "$bin" exec "$name_b" -- /bin/sh -c "$work/serve" >/dev/null 2>&1) &

if wait_for "http://127.0.0.1:$port_a/" "$name_a"; then
	pass "npm run dev (sh -c under SIP) serves :3000 in $name_a"
else
	fail "npm run dev (sh -c under SIP) serves :3000 in $name_a"
fi

if wait_for "http://127.0.0.1:$port_b/" "$name_b"; then
	pass "an #!/usr/bin/env node script through sh -c serves :3000 in $name_b"
else
	fail "an #!/usr/bin/env node script through sh -c serves :3000 in $name_b"
fi

check "nothing on the host's own :3000" "" "$(fetch http://127.0.0.1:3000/)"

check "node through /bin/sh -c inside $name_a reaches its own :3000" "$name_a" \
	"$("$bin" exec "$name_a" -- /bin/sh -c 'node -e "$0"' "$fetch_js" 2>/dev/null)"
check "node through /bin/bash -lc inside $name_b reaches its own :3000" "$name_b" \
	"$("$bin" exec "$name_b" -- /bin/bash -lc 'node -e "$0"' "$fetch_js" 2>/dev/null)"
check "node through /usr/bin/env inside $name_a reaches its own :3000" "$name_a" \
	"$("$bin" exec "$name_a" -- /usr/bin/env node -e "$fetch_js" 2>/dev/null)"
check "DYLD_INSERT_LIBRARIES is back after /bin/sh -c" "yes" \
	"$("$bin" exec "$name_a" -- /bin/sh -c 'node -e "$0"' \
		'console.log(process.env.DYLD_INSERT_LIBRARIES ? "yes" : "no")' 2>/dev/null)"

check "exec exits with sh -c's status" "7" \
	"$("$bin" exec "$name_a" -- /bin/sh -c 'exit 7' >/dev/null 2>&1; echo $?)"
check "exec exits 127 for a missing command" "127" \
	"$("$bin" exec "$name_a" -- no-such-command >/dev/null 2>&1; echo $?)"

limit=$("$bin" exec "$name_a" -- /usr/bin/curl -s -m 2 http://localhost:3000/ 2>/dev/null)
if [ "$limit" = "$name_a" ]; then
	echo "NOTE  /usr/bin/curl reached $name_a's server: SIP didn't strip the library (is SIP off?)"
else
	echo "NOTE  /usr/bin/curl didn't reach $name_a's server, as the README says it can't under SIP"
fi

"$bin" delete "$name_a" "$name_b" >/dev/null 2>&1
sleep 1
check "delete ends the servers" "" "$(pgrep -f "$work/" || true)"

echo
echo "$passed passed, $failed failed"
[ "$failed" = 0 ]
