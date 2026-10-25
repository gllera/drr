"""Shared Claude call for the summary eval (D158): one structured-output
call, with the server-side refusal fallback. The key is read from a file into the
client and never printed."""
import json
import threading
import anthropic

# One client per key file, shared by the --workers threads; the lock keeps two
# threads from building it at once.
_clients = {}
_clients_lock = threading.Lock()


def client(key_file):
    with _clients_lock:
        if key_file not in _clients:
            with open(key_file) as f:
                _clients[key_file] = anthropic.Anthropic(api_key=f.read().strip(), max_retries=4)
        return _clients[key_file]


def call(key_file, model, system, user, schema, effort="low", max_tokens=16000):
    """Returns (parsed JSON or None, usage dict, stop reason)."""
    r = client(key_file).beta.messages.create(
        model=model,
        max_tokens=max_tokens,
        betas=["server-side-fallback-2026-07-01"],
        system=system,
        messages=[{"role": "user", "content": user}],
        output_config={"effort": effort, "format": {"type": "json_schema", "schema": schema}},
        extra_body={"fallbacks": "default"},
    )
    u = r.usage
    usage = {"in": (u.input_tokens or 0) + (u.cache_read_input_tokens or 0) + (u.cache_creation_input_tokens or 0),
             "out": u.output_tokens or 0, "model": r.model}
    if r.stop_reason == "refusal":
        return None, usage, "refusal"
    text = next((b.text for b in r.content if b.type == "text"), None)
    return (json.loads(text) if text else None), usage, r.stop_reason


def add_args(ap):
    """The arguments every script that calls Claude takes."""
    ap.add_argument("--key-file", required=True, help="file holding the Claude API key (never printed)")
    ap.add_argument("--model", default="claude-opus-5-5", help="the model that writes questions and grades (default %(default)s)")
    ap.add_argument("--effort", default="low", choices=["low", "medium", "high"], help="its effort (default %(default)s)")
    ap.add_argument("--workers", type=int, default=6, help="calls in flight at once (default %(default)s)")
