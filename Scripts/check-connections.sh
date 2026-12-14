#!/usr/bin/env bash
# Exercises the connection paths the way a person does — the same routes the panel calls —
# against a live gateway, and says pass or fail for each one.
#
# The connection engine is the part with credentials in it, so it is the part worth testing
# against the real machine: a signed-in CLI is imported, a device flow issues a real code, a
# card mints and carries a real completion. Nothing here invents a credential or touches a
# connection it did not create; the only write this script leaves behind is the one it
# removes at the end.
#
#   Scripts/check-connections.sh              # against ~/Library/Application Support/passybar
#   PASSYBAR_CONFIG_DIR=/tmp/x Scripts/check-connections.sh
#
# Exit 0 when every check passed, 1 otherwise. Reads the gateway key from settings, so it
# never needs one on the command line.

set -uo pipefail

CONFIG_DIR="${PASSYBAR_CONFIG_DIR:-$HOME/Library/Application Support/passybar}"
SETTINGS="$CONFIG_DIR/settings.json"
fails=0

pass() { printf '  \033[32mok\033[0m   %s\n' "$1"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; fails=$((fails + 1)); }
note() { printf '       %s\n' "$1"; }

if [[ ! -f "$SETTINGS" ]]; then
  echo "no settings at $SETTINGS — is the app installed?" >&2
  exit 1
fi

read -r PORT KEY < <(python3 - "$SETTINGS" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
print(doc.get("port") or 0, doc.get("gateway_key") or "")
PY
)
[[ "$PORT" == "0" ]] && PORT=3201
BASE="http://127.0.0.1:$PORT"
HDR=(-H "X-Passy-Gateway-Key: $KEY" -H 'Content-Type: application/json')

# code/body/status in one call, so a check reads as one line of intent.
call() { # method path [body]
  local args=(-s -m "${TIMEOUT:-30}" -o /tmp/passy-check.out -w '%{http_code}' -X "$1" "${HDR[@]}" "$BASE$2")
  [[ $# -ge 3 ]] && args+=(-d "$3")
  curl "${args[@]}"
}

json() { python3 -c "import json,sys; d=json.load(open('/tmp/passy-check.out')); print(eval(sys.argv[1]))" "$1" 2>/dev/null; }
# `call` runs inside a command substitution, so its body is only on disk for the caller.
body() { head -c "${1:-400}" /tmp/passy-check.out 2>/dev/null; }

echo "gateway $BASE (config $CONFIG_DIR)"

# 1. It is our gateway. Another product answering on the same port is a real failure mode:
#    every check below would then be testing a different program's state.
code=$(call GET /health)
if [[ "$code" == "200" ]] && [[ "$(json 'd.get("service","")')" == "passy-bar-gateway" ]]; then
  pass "health is this gateway, not something else on port $PORT"
else
  fail "port $PORT answered $code but not as passy-bar-gateway: $(body)"
  note "stop whatever else holds the port, or set another port in Settings"
  exit 1
fi

# 2. Reads the panel makes on every render.
code=$(call GET /v1/providers)
[[ "$code" == "200" ]] && pass "provider list" || fail "provider list answered $code"
code=$(call GET /v1/providers/oauth)
[[ "$code" == "200" ]] && pass "subscription catalogue" || fail "catalogue answered $code"

# 3. What is connected, so a failure below can be read against it.
call GET /v1/providers >/dev/null
python3 - <<'PY'
import json
d = json.load(open('/tmp/passy-check.out'))['data']
for row in d:
    print('       %-14s %-12s %-10s %s' % (row['name'], row['provider'], row['kind'], row.get('account', '')))
PY

# 4. Error paths must refuse, not half-succeed.
code=$(call POST /v1/providers/oauth/login '{"provider":"nope"}')
[[ "$code" == "400" ]] && pass "unknown subscription refused" || fail "unknown subscription answered $code"
code=$(call POST /v1/providers '{"provider":"custom","baseUrl":"http://127.0.0.1:9/v1"}')
[[ "$code" == "400" ]] && pass "empty key refused" || fail "empty key answered $code"
code=$(call POST /v1/providers '{"provider":"custom","token":"sk-probe"}')
[[ "$code" == "400" ]] && pass "custom endpoint without a URL refused" || fail "no base URL answered $code"
code=$(call POST /v1/providers/oauth/browser '{"provider":"nope"}')
[[ "$code" == "400" ]] && pass "provider with no browser sign-in refused" || fail "browser refusal answered $code"

# 5. A custom endpoint can be added and removed.
code=$(call POST /v1/providers '{"provider":"custom","token":"sk-probe","baseUrl":"http://127.0.0.1:9/v1","name":"Probe gateway"}')
probe=$(json 'd.get("data",{}).get("id","")')
if [[ "$code" == "200" && -n "$probe" ]]; then
  pass "custom endpoint added"
  code=$(call DELETE "/v1/providers/$probe")
  [[ "$code" == "200" ]] && pass "custom endpoint removed" || fail "removing it answered $code"
else
  fail "custom endpoint add answered $code: $(body)"
fi

# 6. Device sign-in starts a real code and cancels cleanly.
code=$(call POST /v1/providers/oauth/device '{"provider":"copilot"}')
session=$(json 'd.get("data",{}).get("session","")')
if [[ "$code" == "200" && -n "$session" ]]; then
  pass "device sign-in issued a code ($(json 'd["data"]["user_code"]'))"
  code=$(call POST /v1/providers/oauth/device/poll "{\"session\":\"$session\"}")
  [[ "$code" == "200" ]] && pass "poll says still waiting" || fail "polling answered $code"
  code=$(call DELETE /v1/providers/oauth/device "{\"session\":\"$session\"}")
  [[ "$code" == "200" ]] && pass "device sign-in cancelled" || fail "cancel answered $code"
  code=$(call POST /v1/providers/oauth/device/poll "{\"session\":\"$session\"}")
  [[ "$code" == "404" ]] && pass "cancelled sign-in is gone" || fail "cancelled session answered $code"
else
  fail "device sign-in answered $code: $(body)"
fi

# 7. The whole point: a key that routes a real request through a plan someone signed in with.
#    Codex only — its login lives in ~/.codex/auth.json, so it answers on a machine that has
#    been set up once. Any other provider would spend someone's quota to prove a GET works.
call GET /v1/providers >/dev/null
codex=$(json '[p["id"] for p in d["data"] if p["provider"] == "openai" and p["kind"] == "subscription"][0]' 2>/dev/null)
if [[ -z "$codex" ]]; then
  note "no Codex subscription on this machine; skipping the live completion"
else
  code=$(call POST /v1/keys "{\"name\":\"connection-check\",\"providers\":[\"$codex\"]}")
  token=$(json 'd.get("key",{}).get("token","")')
  card=$(json 'd.get("key",{}).get("id","")')
  if [[ "$code" == "200" && -n "$token" ]]; then
    pass "card minted"
    TIMEOUT=90
    reply=$(curl -s -m "${TIMEOUT}" -w '\n%{http_code}' -X POST \
      -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
      -d '{"model":"gpt-5.6-luna","messages":[{"role":"user","content":"Reply with exactly: ok"}],"max_tokens":24}' \
      "$BASE/v1/chat/completions")
    status=${reply##*$'\n'}
    text=$(python3 -c "import json,sys;print(json.loads(sys.argv[1])['choices'][0]['message']['content'][:60])" "${reply%$'\n'*}" 2>/dev/null)
    if [[ "$status" == "200" && -n "$text" ]]; then
      pass "live completion through the signed-in plan: \"$text\""
    else
      fail "live completion answered $status: $(echo "${reply%$'\n'*}" | head -c 200)"
    fi
    call POST "/v1/keys/$card/disable" >/dev/null && pass "card removed"
  else
    fail "minting a card answered $code: $(body)"
  fi
fi

echo
if [[ "$fails" -eq 0 ]]; then
  echo "all checks passed"
else
  echo "$fails check(s) failed"
fi
exit $(( fails > 0 ))
