"""Telegram for the intake (stdlib only): messages, pictures, and questions that wait for an answer.

Set TELEGRAM_BOT_TOKEN (from @BotFather) and TELEGRAM_CHAT_ID (your chat with the bot) to turn it on.
Without them nothing is sent and questions get no answer, which the runner treats as unanswered.

Answers arrive one of two ways:
  - polling (the default): the bot reads its own updates with getUpdates while a question waits. The bot
    must have no webhook, and nothing else may poll it. Give the intake a bot of its own.
  - a relay (TELEGRAM_REPLY_RELAY_URL + TELEGRAM_REPLY_RELAY_TOKEN), for a bot that already has a webhook
    elsewhere. The relay keeps the questions and hands back the answers:
      POST {url}/questions        {"text", "options": [..]}  -> {"id"}
      GET  {url}/questions/{id}?wait=50                       -> {"status": "pending"|"answered"|"expired", "answer"}
    both with "Authorization: Bearer {token}".

CLI:  telegram.py send < text        plain text, split at 4096 characters
      telegram.py photo PATH [CAPTION]
"""
import json
import mimetypes
import os
import secrets
import sys
import time
import urllib.error
import urllib.request
import uuid

API = "https://api.telegram.org/bot{token}/{method}"
LIMIT = 4096
POLL_WAIT_S = 50


class NoReplyChannel(Exception):
    """Questions can't be answered: Telegram is off, or the bot can't be polled."""


class Cancelled(Exception):
    pass


def configured():
    return bool(os.environ.get("TELEGRAM_BOT_TOKEN") and os.environ.get("TELEGRAM_CHAT_ID"))


def _creds():
    token = os.environ.get("TELEGRAM_BOT_TOKEN", "")
    chat = os.environ.get("TELEGRAM_CHAT_ID", "")
    if not token or not chat:
        raise RuntimeError("TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID not set")
    return token, chat


def _call(method, data=None, body=None, content_type=None, timeout=30):
    token, _ = _creds()
    if body is None:
        body = json.dumps(data or {}).encode()
        content_type = "application/json"
    req = urllib.request.Request(API.format(token=token, method=method), data=body,
                                 headers={"Content-Type": content_type})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.load(r).get("result")
    except urllib.error.HTTPError as e:
        # Never echo the URL: it carries the token.
        detail = e.read()[:300]
        if e.code == 409:
            raise NoReplyChannel("the bot has a webhook or another program is polling it (HTTP 409)") from None
        raise RuntimeError(f"Telegram {method} failed: HTTP {e.code} {detail!r}") from None
    except urllib.error.URLError as e:
        raise RuntimeError(f"Telegram {method} failed: {e.reason}") from None


def _chunks(text):
    """Split on line boundaries so no chunk exceeds LIMIT."""
    out, cur = [], ""
    for para in text.split("\n"):
        while len(para) > LIMIT:
            out.append(para[:LIMIT])
            para = para[LIMIT:]
        if len(cur) + len(para) + 1 > LIMIT:
            out.append(cur)
            cur = para
        else:
            cur = f"{cur}\n{para}" if cur else para
    if cur:
        out.append(cur)
    return out or [""]


def send(text, reply_markup=None):
    """Send a message; returns the last message sent."""
    _, chat = _creds()
    last = None
    chunks = _chunks(text.strip() or "(empty message)")
    for i, chunk in enumerate(chunks):
        data = {"chat_id": chat, "text": chunk, "disable_web_page_preview": True}
        if reply_markup and i == len(chunks) - 1:
            data["reply_markup"] = reply_markup
        last = _call("sendMessage", data)
    return last


def photo(path, caption=""):
    _, chat = _creds()
    boundary = uuid.uuid4().hex
    mime = mimetypes.guess_type(path)[0] or "image/jpeg"
    with open(path, "rb") as f:
        blob = f.read()
    parts = []
    for name, value in (("chat_id", chat), ("caption", caption[:1024])):
        parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"\r\n\r\n{value}\r\n'.encode())
    fname = os.path.basename(path).replace('"', "")
    parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="photo"; filename="{fname}"\r\n'
                 f"Content-Type: {mime}\r\n\r\n".encode() + blob + b"\r\n")
    parts.append(f"--{boundary}--\r\n".encode())
    _call("sendPhoto", body=b"".join(parts), content_type=f"multipart/form-data; boundary={boundary}")


# --- questions -------------------------------------------------------------------------------------------

def _offset_file():
    return os.path.join(os.environ.get("INTAKE_DATA", "/data"), "telegram-offset")


def _load_offset():
    try:
        with open(_offset_file()) as f:
            return int(f.read().strip() or 0)
    except (OSError, ValueError):
        return 0


def _save_offset(offset):
    try:
        with open(_offset_file(), "w") as f:
            f.write(str(offset))
    except OSError:
        pass


def _ask_polling(question, options, deadline, cancel, progress):
    _, chat = _creds()
    qid = secrets.token_hex(4)
    markup = None
    if options:
        markup = {"inline_keyboard": [[{"text": o[:60], "callback_data": f"{qid}:{i}"}] for i, o in enumerate(options)]}
    hint = "Tap an option, or reply with your own answer." if options else "Reply with your answer."
    msg = send(f"❓ {question}\n\n{hint}", reply_markup=markup)
    asked_id = msg["message_id"] if msg else None
    offset = _load_offset()
    start = time.time()
    while time.time() < deadline:
        if cancel is not None and cancel.is_set():
            raise Cancelled()
        progress(time.time() - start, deadline - start, "waiting for an answer on Telegram")
        try:
            updates = _call("getUpdates", {"offset": offset, "timeout": POLL_WAIT_S,
                                           "allowed_updates": ["message", "callback_query"]},
                            timeout=POLL_WAIT_S + 15) or []
        except RuntimeError:
            if cancel is not None and cancel.wait(30):
                raise Cancelled()
            continue
        for u in updates:
            offset = max(offset, u["update_id"] + 1)
            cb = u.get("callback_query")
            if cb and str(cb.get("message", {}).get("chat", {}).get("id")) == str(chat):
                data = cb.get("data", "")
                if data.startswith(qid + ":"):
                    choice = options[int(data.split(":", 1)[1])]
                    _save_offset(offset)
                    try:
                        _call("answerCallbackQuery", {"callback_query_id": cb["id"], "text": choice[:180]})
                        _call("editMessageReplyMarkup", {"chat_id": chat, "message_id": asked_id,
                                                         "reply_markup": {"inline_keyboard": []}})
                        send(f"✔ {choice}")
                    except RuntimeError:
                        pass
                    return choice
            m = u.get("message")
            if m and str(m.get("chat", {}).get("id")) == str(chat) and m.get("text") \
                    and not m["text"].startswith("/") and m.get("message_id", 0) > (asked_id or 0):
                _save_offset(offset)
                return m["text"].strip()
        _save_offset(offset)
    return None


def _relay(method, path, body=None, timeout=70):
    url = os.environ["TELEGRAM_REPLY_RELAY_URL"].rstrip("/")
    req = urllib.request.Request(url + path, method=method,
                                 data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Authorization": f"Bearer {os.environ['TELEGRAM_REPLY_RELAY_TOKEN']}",
                                          "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)


def _ask_relay(question, options, deadline, cancel, progress):
    body = {"text": question, "options": options}
    qid = _relay("POST", "/questions", body)["id"]
    start, reasks = time.time(), 0

    def pause(seconds):
        if cancel is not None and cancel.wait(seconds):
            raise Cancelled()
        if cancel is None:
            time.sleep(seconds)

    while time.time() < deadline:
        if cancel is not None and cancel.is_set():
            raise Cancelled()
        progress(time.time() - start, deadline - start, "waiting for an answer on Telegram")
        try:
            r = _relay("GET", f"/questions/{qid}?wait={POLL_WAIT_S}")
        except urllib.error.HTTPError as e:
            # 404: the relay restarted and forgot the question. Ask again, a few times at most.
            if e.code == 404 and reasks < 3:
                reasks += 1
                try:
                    qid = _relay("POST", "/questions", body)["id"]
                except OSError:
                    pause(30)
                continue
            pause(30)
            continue
        except OSError:
            pause(30)
            continue
        if r.get("status") == "answered":
            return r.get("answer", "")
        if r.get("status") == "expired":
            break
    return None


def ask(question, options=None, timeout_s=12 * 3600, cancel=None, progress=lambda *a: None):
    """Ask on Telegram and wait. Returns the answer, or None when none came in time.
    Raises NoReplyChannel when Telegram is off or the bot can't be polled."""
    if not configured():
        raise NoReplyChannel("Telegram is not set up")
    options = [o.strip() for o in (options or []) if o and o.strip()][:6]
    deadline = time.time() + timeout_s
    if os.environ.get("TELEGRAM_REPLY_RELAY_URL") and os.environ.get("TELEGRAM_REPLY_RELAY_TOKEN"):
        return _ask_relay(question, options, deadline, cancel, progress)
    return _ask_polling(question, options, deadline, cancel, progress)


if __name__ == "__main__":
    try:
        if len(sys.argv) >= 2 and sys.argv[1] == "send":
            send(sys.stdin.read())
        elif len(sys.argv) >= 3 and sys.argv[1] == "photo":
            photo(sys.argv[2], sys.argv[3] if len(sys.argv) > 3 else "")
        else:
            sys.exit(__doc__)
    except (RuntimeError, NoReplyChannel) as e:
        sys.exit(f"telegram.py: {e}")
