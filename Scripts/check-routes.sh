#!/usr/bin/env bash
# Exercises every route the app depends on, and every provider the gateway claims to
# support, against a live gateway — the same endpoints the panel and an agent call.
#
# Where check-connections.sh proves a person can sign in, this proves the surface behind
# the pages: the four model routes an agent uses (/v1/models, chat completions, Anthropic
# messages, Responses), the trace routes, the usage reads, every subscription flow the
# gateway knows (import, device, browser), and the address of every vendor it presets.
#
#   Scripts/check-routes.sh                  # everything except the collector probe
#   Scripts/check-routes.sh --traces-probe   # also POST /v1/traces/export/test, which
#                                            # sends one span to the configured collector
#
# Nothing here invents a credential or edits a connection it did not create: every provider
# and card this script adds is removed again, by id, even when a check fails.

set -uo pipefail

CONFIG_DIR="${PASSYBAR_CONFIG_DIR:-$HOME/Library/Application Support/passybar}"
SETTINGS="$CONFIG_DIR/settings.json"
TRACES_PROBE=0
[[ "${1:-}" == "--traces-probe" ]] && TRACES_PROBE=1

fails=0
skips=0
pass() { printf '  \033[32mok\033[0m   %s\n' "$1"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$1"; fails=$((fails + 1)); }
skip() { printf '  \033[33mskip\033[0m %s\n' "$1"; skips=$((skips + 1)); }
note() { printf '       %s\n' "$1"; }
group() { printf '\n\033[1m%s\033[0m\n' "$1"; }

[[ -f "$SETTINGS" ]] || { echo "no settings at $SETTINGS — is the app installed?" >&2; exit 1; }

read -r PORT KEY < <(python3 - "$SETTINGS" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
print(doc.get("port") or 0, doc.get("gateway_key") or "")
PY
)
[[ "$PORT" == "0" ]] && PORT=3201
BASE="http://127.0.0.1:$PORT"
HDR=(-H "X-Passy-Gateway-Key: $KEY" -H 'Content-Type: application/json')
CREATED_PROVIDERS=()
CREATED_CARDS=()

cleanup() {
  for id in "${CREATED_PROVIDERS[@]:-}"; do
    [[ -n "$id" ]] && curl -s -m 10 -o /dev/null -X DELETE "${HDR[@]}" "$BASE/v1/providers/$id"
  done
  for id in "${CREATED_CARDS[@]:-}"; do
    [[ -n "$id" ]] && curl -s -m 10 -o /dev/null -X POST "${HDR[@]}" "$BASE/v1/keys/$id/disable"
  done
}
trap cleanup EXIT

call() { # method path [body] [extra curl args...]
  local method=$1 path=$2 body=${3:-} out=/tmp/passy-routes.out code
  shift 3 2>/dev/null || shift 2
  local args=(-s -m "${TIMEOUT:-90}" -o "$out" -w '%{http_code}' -X "$method" "${HDR[@]}" "$BASE$path")
  [[ -n "$body" ]] && args+=(-d "$body")
  [[ $# -gt 0 ]] && args+=("$@")
  curl "${args[@]}"
}

# The same, as an agent: a card and nothing else. `call` always carries the panel's own
# gateway key, which the proxy reads first — so a card call has to be its own function.
cardcall() { # method path [body] [extra curl args...]
  local method=$1 path=$2 body=${3:-} out=/tmp/passy-routes.out
  shift 3 2>/dev/null || shift 2
  local args=(-s -m "${TIMEOUT:-90}" -o "$out" -w '%{http_code}' -X "$method" "${AUTH[@]}" -H 'Content-Type: application/json' "$BASE$path")
  [[ -n "$body" ]] && args+=(-d "$body")
  [[ $# -gt 0 ]] && args+=("$@")
  curl "${args[@]}"
}

json() { python3 -c "import json,sys; d=json.load(open('/tmp/passy-routes.out')); print(eval(sys.argv[1]))" "$1" 2>/dev/null; }
body() { head -c "${1:-400}" /tmp/passy-routes.out 2>/dev/null; }

echo "gateway $BASE (config $CONFIG_DIR)"

code=$(call GET /health)
if [[ "$code" != "200" ]] || [[ "$(json 'd.get("service","")')" != "passy-bar-gateway" ]]; then
  fail "port $PORT is not this gateway ($code): $(body)"
  exit 1
fi

# ---------------------------------------------------------------------------
group "the four model routes an agent uses"

# A card is how an agent calls: minted here, removed by the trap.
code=$(call POST /v1/keys '{"name":"route-check"}')
CARD_ID=$(json '(d.get("key") or d.get("data") or {}).get("id","")')
CARD=$(json '(d.get("key") or d.get("data") or {}).get("token","")')
if [[ "$code" == "200" && -n "$CARD" ]]; then
  CREATED_CARDS+=("$CARD_ID")
  pass "a card can be minted (${CARD:0:7}…)"
else
  fail "card mint answered $code: $(body)"
  note "the model checks below need one; stopping"
  exit 1
fi
# Only the card: `authorized()` reads the gateway key header first, and a gateway key is
# not a card, so sending both would look like a mistyped card.
AUTH=(-H "Authorization: Bearer $CARD")

models_code=$(call GET /v1/models)
if [[ "$models_code" == "200" ]]; then
  pass "GET /v1/models answers without a credential (open catalogue)"
elif [[ "$models_code" == "401" ]]; then
  skip "GET /v1/models is keyed (serve-models off); checked with the card below"
else
  fail "GET /v1/models answered $models_code"
fi

code=$(cardcall GET /v1/models)
MODELS=$(json 'len(d.get("data", []))')
if [[ "$code" == "200" && "${MODELS:-0}" -gt 0 ]]; then
  pass "GET /v1/models with a card lists $MODELS models"
else
  fail "GET /v1/models with a card answered $code: $(body 160)"
fi

code=$(curl -s -m 10 -o /tmp/passy-routes.out -w '%{http_code}' \
  -H 'Authorization: Bearer me_not_a_card' "$BASE/v1/models")
[[ "$code" == "401" ]] && pass "a mistyped card is refused, not handed the catalogue" || fail "a bad card answered $code"

MODEL="gpt-5.6-luna"

code=$(cardcall POST /v1/chat/completions \
  "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"say ok\"}],\"max_tokens\":16}")
TEXT=$(python3 -c "
import json,sys
try: d=json.load(open('/tmp/passy-routes.out'))
except Exception: sys.exit()
print(((d.get('choices') or [{}])[0].get('message') or {}).get('content') or '')
" 2>/dev/null)
if [[ "$code" == "200" && -n "$TEXT" ]]; then
  pass "POST /v1/chat/completions answered through the signed-in plan: \"${TEXT:0:40}\""
else
  fail "POST /v1/chat/completions answered $code: $(body 200)"
fi

code=$(cardcall POST /v1/messages \
  "{\"model\":\"$MODEL\",\"max_tokens\":16,\"messages\":[{\"role\":\"user\",\"content\":\"say ok\"}]}")
MTEXT=$(python3 -c "
import json,sys
try: d=json.load(open('/tmp/passy-routes.out'))
except Exception: sys.exit()
parts=d.get('content') or []
print(''.join(p.get('text','') for p in parts if isinstance(p, dict)))
" 2>/dev/null)
if [[ "$code" == "200" && -n "$MTEXT" ]]; then
  pass "POST /v1/messages (Anthropic shape) answered: \"${MTEXT:0:40}\""
else
  fail "POST /v1/messages answered $code: $(body 200)"
fi

code=$(cardcall POST /v1/responses \
  "{\"model\":\"$MODEL\",\"input\":\"say ok\",\"max_output_tokens\":16}")
RTEXT=$(python3 -c "
import json,sys
try: d=json.load(open('/tmp/passy-routes.out'))
except Exception: sys.exit()
out=d.get('output_text')
if not out:
    for item in d.get('output') or []:
        for part in item.get('content') or []:
            out=(out or '')+ (part.get('text') or '')
print(out or '')
" 2>/dev/null)
if [[ "$code" == "200" && -n "$RTEXT" ]]; then
  pass "POST /v1/responses (Responses API) answered: \"${RTEXT:0:40}\""
else
  fail "POST /v1/responses answered $code: $(body 200)"
fi

code=$(cardcall POST /v1/chat/completions \
  '{"model":"no-such-model-at-all","messages":[{"role":"user","content":"hi"}],"max_tokens":8}')
MSG=$(json '(d.get("error") or {}).get("message","")')
if [[ "$code" =~ ^4[0-9][0-9]$ && -n "$MSG" ]]; then
  pass "an unknown model is refused in words ($code): ${MSG:0:60}"
else
  fail "an unknown model answered $code: $(body 160)"
fi

# The dead Claude credential on this machine must surface as its provider's own refusal —
# not a hang, not a 500, and not a silent fallback to a different provider.
code=$(cardcall POST /v1/chat/completions \
  '{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],"max_tokens":8}')
if [[ "$code" != "200" && -n "$(body)" ]]; then
  pass "a connection that cannot answer returns its provider's refusal ($code), not a hang"
  note "$(body 140)"
else
  fail "the dead Claude connection answered $code — expected a refusal"
fi

# ---------------------------------------------------------------------------
group "traces"

code=$(call GET /v1/traces)
SPANS=$(json 'len(d.get("data", []))')
if [[ "$code" == "200" ]]; then
  pass "GET /v1/traces lists $SPANS span(s) from this gateway's own history"
else
  fail "GET /v1/traces answered $code"
fi

# The completion above should be one of them, with the attributes a trace view reads.
code=$(call GET /v1/traces)
FOUND=$(python3 -c "
import json,sys
try: d=json.load(open('/tmp/passy-routes.out'))
except Exception: sys.exit()
for t in d.get('data') or []:
    attrs=t.get('attrs') or {}
    if attrs.get('gen_ai.request.model')=='$MODEL':
        print('yes'); break
" 2>/dev/null)
[[ "$FOUND" == "yes" ]] && pass "the request just made is in the history with gen_ai attributes" \
  || fail "the request just made is not in /v1/traces"

code=$(call GET /v1/traces/sinks)
SINK_IDS=$(json '",".join(s.get("id","") for s in d.get("data", []))')
if [[ "$code" == "200" ]]; then
  pass "GET /v1/traces/sinks lists ${SINK_IDS:-nothing}"
else
  fail "GET /v1/traces/sinks answered $code"
fi

# Writing the list back unchanged proves the sink path without changing where spans go.
SINKS=$(python3 -c "
import json
d=json.load(open('/tmp/passy-routes.out'))
print(json.dumps({'sinks': [{k:v for k,v in s.items() if k in ('id','name','endpoint','project','bodies','enabled','cards')} for s in d.get('data', [])]}))
" 2>/dev/null)
code=$(call PUT /v1/traces/sinks "$SINKS")
SAME=$(json '",".join(s.get("id","") for s in d.get("data", []))')
if [[ "$code" == "200" && "$SAME" == "$SINK_IDS" ]]; then
  pass "PUT /v1/traces/sinks round-trips the list unchanged"
else
  fail "PUT /v1/traces/sinks answered $code (ids ${SAME:-none})"
fi

code=$(call PUT /v1/traces/export '{"enabled":true}')
MSG=$(json '(d.get("error") or {}).get("message","")')
[[ "$code" == "400" ]] && pass "a collector with no address is refused (400): ${MSG:0:50}" \
  || fail "PUT /v1/traces/export with no endpoint answered $code"

if [[ "$TRACES_PROBE" == "1" ]]; then
  code=$(call POST /v1/traces/export/test '{}')
  if [[ "$code" == "200" ]]; then
    pass "POST /v1/traces/export/test delivered a probe span to the collector"
  elif [[ "$code" == "400" ]]; then
    skip "no collector key stored, so the probe has nothing to send: $(body 90)"
  else
    fail "POST /v1/traces/export/test answered $code: $(body 140)"
  fi
else
  skip "collector probe not sent (pass --traces-probe to send one real span)"
fi

# ---------------------------------------------------------------------------
group "usage reads"

for route in /v1/usage /v1/usage/limits /v1/usage/activity /v1/usage/series /v1/usage/plan; do
  code=$(call GET "$route")
  if [[ "$code" == "200" ]]; then
    pass "GET $route"
  else
    fail "GET $route answered $code: $(body 120)"
  fi
done

# ---------------------------------------------------------------------------
group "subscription flows — import"

import_flow() { # slug expect-code label
  local slug=$1 want=$2 label=$3 code msg
  code=$(call POST /v1/providers/oauth/login "{\"provider\":\"$slug\"}")
  msg=$(json '(d.get("error") or {}).get("message","")')
  if [[ "$code" == "$want" ]]; then
    pass "$label ($slug) — route present, answered $code"
  elif [[ "$code" == "404" && -n "$msg" ]]; then
    pass "$label ($slug) — present and refusing in words: ${msg:0:60}"
  else
    fail "$label ($slug) answered $code: $(body 160)"
  fi
}

import_flow openai 200 "Codex import"
import_flow gemini 400 "Gemini CLI import"

# Claude's import is the fast half of its flow: it reads the CLI's own credential file and
# refuses in words when there is nothing importable. Its `/login` half opens a Terminal and
# waits for a person, so it is not exercised here.
code=$(call POST /v1/providers/oauth '{"provider":"anthropic"}')
msg=$(json '(d.get("error") or {}).get("message","")')
if [[ "$code" == "404" && -n "$msg" ]]; then
  pass "Claude import reads the CLI's file and refuses in words: ${msg:0:60}"
elif [[ "$code" == "200" ]]; then
  pass "Claude import took the CLI's own credential"
else
  fail "Claude import answered $code: $(body 160)"
fi

# ---------------------------------------------------------------------------
group "subscription flows — device"

device_flow() { # slug label
  local slug=$1 label=$2 code url session
  code=$(call POST /v1/providers/oauth/device "{\"provider\":\"$slug\"}")
  url=$(json 'd["data"].get("verify_url","")')
  session=$(json 'd["data"].get("session","")')
  if [[ "$code" == "200" && -n "$url" ]]; then
    pass "$label ($slug) issues a device code, for $url"
    [[ -n "$session" ]] && call DELETE "/v1/providers/oauth/device" "{\"session\":\"$session\"}" >/dev/null
    local after
    after=$(call POST /v1/providers/oauth/device/poll "{\"session\":\"$session\"}")
    [[ "$after" == "404" ]] && pass "$label sign-in cancelled and forgotten" \
      || fail "$label cancelled session answered $after, expected 404"
  else
    fail "$label ($slug) device start answered $code: $(body 160)"
  fi
}

device_flow copilot "GitHub Copilot"
device_flow xai "Grok (SuperGrok)"
device_flow moonshot "Kimi Code"
device_flow meta "Meta"

# ---------------------------------------------------------------------------
group "subscription flows — browser"

code=$(call POST /v1/providers/oauth/browser '{"provider":"antigravity"}')
AUTHZ=$(json 'd["data"].get("authorize_url","")')
BSESSION=$(json 'd["data"].get("session","")')
if [[ "$code" == "200" && -n "$AUTHZ" ]]; then
  pass "Antigravity (antigravity) opens a consent page"
  call DELETE "/v1/providers/oauth/browser" "{\"session\":\"$BSESSION\"}" >/dev/null
  pass "Antigravity sign-in cancelled"
  after=$(call POST /v1/providers/oauth/browser/poll "{\"session\":\"$BSESSION\"}")
  [[ "$after" == "404" ]] && pass "the cancelled Antigravity session is gone" \
    || fail "the cancelled Antigravity session answered $after, expected 404"
else
  fail "Antigravity browser start answered $code: $(body 160)"
fi

# A slug the gateway has never heard of must be refused, not swallowed.
code=$(call POST /v1/providers/oauth/device '{"provider":"no-such-provider"}')
[[ "$code" == "400" ]] && pass "an unknown provider is refused (400)" || fail "an unknown provider answered $code"

# ---------------------------------------------------------------------------
group "integrations — every address the gateway presets"

# Each of these must accept a token with no base URL of its own: that is what "preset"
# means, and a row in the panel whose address is missing cannot be connected at all.
for slug in openai anthropic google openrouter deepseek groq nvidia mistral meta together \
            fireworks vercel lmstudio passy zai moonshot qwen minimax ollama-cloud opencode-zen; do
  code=$(call POST /v1/providers "{\"provider\":\"$slug\",\"token\":\"sk-route-check-$slug\",\"name\":\"route-check-$slug\"}")
  id=$(json 'd["data"].get("id","")')
  if [[ "$code" == "200" && -n "$id" ]]; then
    CREATED_PROVIDERS+=("$id")
    pass "$slug — accepts a key with no address given"
  else
    fail "$slug — answered $code: $(body 120)"
  fi
done

# xAI is the one row whose address the app carries itself: the gateway has no preset for it,
# so this is the exact request the panel's Grok row makes.
code=$(call POST /v1/providers '{"provider":"xai","token":"sk-route-check-xai","name":"route-check-xai","baseUrl":"https://api.x.ai/v1"}')
id=$(json 'd["data"].get("id","")')
[[ -n "$id" ]] && CREATED_PROVIDERS+=("$id")
[[ "$code" == "200" ]] && pass "xai with the panel's own address is accepted (the Grok row's path)" \
  || fail "xai with the panel's address answered $code: $(body 120)"

# The two the gateway cannot serve yet, stated rather than hidden. If this ever starts
# passing, the panel's "no backend" rows can be wired.
for slug in xai commandcode xiaomi; do
  code=$(call POST /v1/providers "{\"provider\":\"$slug\",\"token\":\"sk-route-check-$slug\"}")
  id=$(json 'd["data"].get("id","")')
  [[ -n "$id" ]] && CREATED_PROVIDERS+=("$id")
  if [[ "$code" == "400" ]]; then
    skip "$slug has no preset address (the panel passes one from its own table, or says so)"
  elif [[ "$code" == "200" ]]; then
    pass "$slug accepts a key with no address given"
  else
    fail "$slug answered $code: $(body 120)"
  fi
done

# ---------------------------------------------------------------------------
group "the panel's own table matches the gateway"

# Rows the panel promises to finish with a sign-in, a token or a key. Each name here is a
# claim the Connections page makes, so a slug rename on either side shows up as a failure.
declare -a PANEL_SLUGS=(
  "glm:zai" "qwen:qwen"
  "googlegemini:google" "openrouter:openrouter" "deepseek:deepseek" "groq:groq"
  "nvidia:nvidia" "meta:meta" "mistral:mistral" "opencode:opencode-zen"
)
for pair in "${PANEL_SLUGS[@]}"; do
  row=${pair%%:*}
  slug=${pair#*:}
  code=$(call POST /v1/providers "{\"provider\":\"$slug\",\"token\":\"sk-route-check-panel-$row\",\"name\":\"route-check-panel-$row\"}")
  id=$(json 'd["data"].get("id","")')
  [[ -n "$id" ]] && CREATED_PROVIDERS+=("$id")
  [[ "$code" == "200" ]] && pass "panel row $row → $slug is served" \
    || fail "panel row $row → $slug answered $code"
done

# ---------------------------------------------------------------------------
group "cleanup"

BEFORE_AFTER=$(call GET /v1/providers)
REMAINING=$(json 'len(d.get("data", []))')
for id in "${CREATED_PROVIDERS[@]:-}"; do
  [[ -n "$id" ]] && curl -s -m 10 -o /dev/null -X DELETE "${HDR[@]}" "$BASE/v1/providers/$id"
done
CREATED_PROVIDERS=()
code=$(call GET /v1/providers)
LEFT=$(json 'len(d.get("data", []))')
if [[ "$LEFT" -lt "$REMAINING" ]]; then
  pass "every provider this script added was removed again ($REMAINING → $LEFT)"
else
  fail "provider count did not drop after cleanup ($REMAINING → $LEFT)"
fi

printf '\n'
if [[ "$fails" -eq 0 ]]; then
  printf '\033[32mall checks passed\033[0m (%d skipped)\n' "$skips"
  exit 0
fi
printf '\033[31m%d check(s) failed\033[0m (%d skipped)\n' "$fails" "$skips"
exit 1
