#!/usr/bin/env python3
"""MCP server (stdio) that gives the unattended intake agent a line to the library's owner on Telegram.

Tools:
  notify(text)                                       one-way message
  send_photo(path, caption)                          one-way picture (artwork candidates)
  ask_user(question, options, images, timeout_minutes)
                                                     waits until the owner answers or the time runs out

The runner starts it only when Telegram is set up (see telegram.py). An unanswered question comes back
as NO ANSWER, and a bot that can't be polled as NO REPLY CHANNEL; the skill says what to do with both.

Long waits: Claude Code gives up on a tool call that sends nothing for a while, so ask_user sends
notifications/progress on every poll when the call carries a progressToken, and the runner's MCP config
sets this server's "timeout" above INTAKE_ASK_TIMEOUT_MIN. Each tools/call runs in its own thread and
honours notifications/cancelled, so an abandoned question never blocks the next one.
"""
import json
import os
import sys
import threading

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import telegram as tg  # noqa: E402

MAX_TIMEOUT_MIN = int(os.environ.get("INTAKE_ASK_TIMEOUT_MIN", "720"))

_out_lock = threading.Lock()
_cancels = {}  # request id -> threading.Event
_cancels_lock = threading.Lock()

TOOLS = [
    {
        "name": "notify",
        "description": "Send the owner a one-way Telegram message. Use sparingly: the final summary is sent for you.",
        "inputSchema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]},
    },
    {
        "name": "send_photo",
        "description": "Send the owner a picture on Telegram (e.g. an artwork candidate) with an optional caption.",
        "inputSchema": {"type": "object", "properties": {
            "path": {"type": "string", "description": "Absolute path to a JPEG/PNG on this machine"},
            "caption": {"type": "string"}}, "required": ["path"]},
    },
    {
        "name": "ask_user",
        "description": ("Ask the owner a question on Telegram and wait for the answer. Offer 2-6 short options when "
                        "the choice is closed; the owner can always reply with free text instead. Attach images "
                        "(absolute paths) to show artwork candidates. Returns the answer, or says none came."),
        "inputSchema": {"type": "object", "properties": {
            "question": {"type": "string"},
            "options": {"type": "array", "items": {"type": "string"}},
            "images": {"type": "array", "items": {"type": "string"}},
            "timeout_minutes": {"type": "integer", "description": f"at most {MAX_TIMEOUT_MIN} (the default)"}},
            "required": ["question"]},
    },
]


def ask_user(args, cancel, progress):
    question = args["question"].strip()
    for img in args.get("images") or []:
        try:
            tg.photo(img, "")
        except (OSError, RuntimeError) as e:
            question += f"\n(could not attach {os.path.basename(img)}: {e})"
    minutes = min(int(args.get("timeout_minutes") or MAX_TIMEOUT_MIN), MAX_TIMEOUT_MIN)
    try:
        answer = tg.ask(question, args.get("options"), timeout_s=60 * minutes, cancel=cancel, progress=progress)
    except tg.NoReplyChannel as e:
        return (f"NO REPLY CHANNEL: answers can't be received ({e}). Treat the question as unanswered, "
                "and mention it in your final summary.")
    if answer is None:
        return "NO ANSWER: the owner did not answer in time. Treat the question as unanswered."
    return f"The owner answered: {answer}"


def call(name, args, cancel, progress):
    if name == "notify":
        tg.send(args["text"])
        return "sent"
    if name == "send_photo":
        tg.photo(args["path"], args.get("caption", ""))
        return "sent"
    if name == "ask_user":
        return ask_user(args, cancel, progress)
    raise ValueError(f"unknown tool {name}")


def send(obj):
    with _out_lock:
        sys.stdout.write(json.dumps(obj) + "\n")
        sys.stdout.flush()


def reply(msg_id, result=None, error=None):
    out = {"jsonrpc": "2.0", "id": msg_id}
    if error:
        out["error"] = error
    else:
        out["result"] = result
    send(out)


def run_tool(msg_id, params, cancel):
    token = (params.get("_meta") or {}).get("progressToken")

    def progress(done, total, message):
        if token is not None:
            send({"jsonrpc": "2.0", "method": "notifications/progress",
                  "params": {"progressToken": token, "progress": round(done, 1), "total": total, "message": message}})

    try:
        text, is_error = call(params["name"], params.get("arguments") or {}, cancel, progress), False
    except tg.Cancelled:
        return  # the client gave up on this request; it expects no response
    except Exception as e:  # report to the agent, keep serving
        text, is_error = f"{type(e).__name__}: {e}", True
    finally:
        with _cancels_lock:
            _cancels.pop(msg_id, None)
    reply(msg_id, {"content": [{"type": "text", "text": text}], "isError": is_error})


def main():
    for line in sys.stdin:
        if not line.strip():
            continue
        msg = json.loads(line)
        method, msg_id = msg.get("method"), msg.get("id")
        if msg_id is None:
            if method == "notifications/cancelled":
                rid = (msg.get("params") or {}).get("requestId")
                with _cancels_lock:
                    ev = _cancels.get(rid)
                if ev:
                    ev.set()
            continue  # other notifications (initialized, ...) need no answer
        if method == "initialize":
            reply(msg_id, {"protocolVersion": msg["params"].get("protocolVersion", "2025-06-18"),
                           "capabilities": {"tools": {}},
                           "serverInfo": {"name": "intake-telegram", "version": "2.0"}})
        elif method == "tools/list":
            reply(msg_id, {"tools": TOOLS})
        elif method == "tools/call":
            cancel = threading.Event()
            with _cancels_lock:
                _cancels[msg_id] = cancel
            threading.Thread(target=run_tool, args=(msg_id, msg["params"], cancel), daemon=True).start()
        elif method == "ping":
            reply(msg_id, {})
        else:
            reply(msg_id, error={"code": -32601, "message": f"method not found: {method}"})
    # stdin closed: the client is gone; daemon threads die with us


if __name__ == "__main__":
    main()
