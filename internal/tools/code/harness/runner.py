"""Runs the function of a tool once, or checks that its code can be read."""
import dataclasses
import io
import json
import sys


def fail(line, column, message):
    print(json.dumps({"line": line or 0, "column": column or 0, "message": message}))


def load(path):
    with open(path, encoding="utf-8") as f:
        code = compile(f.read(), "tool.py", "exec")
    space = {"__name__": "tool"}
    module = type(sys)("tool")
    module.__dict__.update(space)
    sys.modules["tool"] = module
    exec(code, module.__dict__)
    return module


def check(path):
    import traceback
    try:
        module = load(path)
        for name in ("Input", "Output", "run"):
            if not hasattr(module, name):
                return fail(0, 0, "the code has no " + name)
        for name in ("Input", "Output"):
            if not dataclasses.is_dataclass(getattr(module, name)):
                return fail(0, 0, name + " needs @dataclass above it")
    except SyntaxError as e:
        return fail(e.lineno, e.offset, e.msg)
    except Exception as e:
        frames = [f for f in traceback.extract_tb(e.__traceback__) if f.filename == "tool.py"]
        return fail(frames[-1].lineno if frames else 0, 0, f"{type(e).__name__}: {e}")


def rehearse(answer, sent):
    import urllib.request
    import urllib.response
    from email.message import Message

    class Pretended(urllib.request.BaseHandler):
        handler_order = 1

        def answer(self, req):
            body = req.data or b""
            if not isinstance(body, bytes):
                body = b"".join(body) if not hasattr(body, "read") else body.read()
            sent.append({"method": req.get_method(), "url": req.full_url, "body": body[:32768].decode("utf-8", "replace")})
            headers = Message()
            headers["Content-Type"] = "application/json"
            response = urllib.response.addinfourl(io.BytesIO(answer["body"].encode()), headers, req.full_url, answer["status"])
            response.msg = "answer"
            return response

        http_open = https_open = ftp_open = answer

    opener = urllib.request.OpenerDirector()
    for handler in (Pretended(), urllib.request.HTTPErrorProcessor(), urllib.request.HTTPDefaultErrorHandler()):
        opener.add_handler(handler)
    urllib.request.install_opener(opener)


def inside(error, functions):
    """Says if the error came up inside one of the functions."""
    codes = [f.__code__ for f in functions]
    trace = error.__traceback__
    while trace is not None:
        if trace.tb_frame.f_code in codes:
            return True
        trace = trace.tb_next
    return False


def connecting(error):
    """Says if the error came up while the connection was being made, encryption included."""
    import socket
    making = [socket.create_connection]
    if "ssl" in sys.modules:
        making.append(sys.modules["ssl"].SSLSocket.do_handshake)
    return inside(error, making)


def redirected(error):
    """Says if a redirect led nowhere, which comes after a request that did arrive."""
    if "urllib.request" not in sys.modules:
        return False
    import urllib.error
    import urllib.request
    # Any other status is the answer of the address where the redirect led.
    if isinstance(error, urllib.error.HTTPError) and error.code not in (301, 302, 303):
        return False
    # The handler has this function for every redirect, and opens the next address inside it.
    return inside(error, [urllib.request.HTTPRedirectHandler.http_error_302])


def cut(error):
    """Says if a connection broke after it was made, so the other side may have acted."""
    import http.client
    import socket
    broken = (ConnectionResetError, ConnectionAbortedError, BrokenPipeError, TimeoutError, socket.timeout,
              http.client.BadStatusLine, http.client.IncompleteRead)
    # Some installations have no ssl, and then nothing used it.
    if "ssl" in sys.modules:
        broken += (sys.modules["ssl"].SSLEOFError,)
    if "smtplib" in sys.modules:
        broken += (sys.modules["smtplib"].SMTPServerDisconnected,)
    seen = []
    while error is not None and error not in seen:
        if redirected(error):
            return True
        if isinstance(error, broken):
            return not connecting(error)
        seen.append(error)
        reason = getattr(error, "reason", None)
        error = reason if isinstance(reason, BaseException) else error.__cause__ or error.__context__
    return False


def main():
    out = sys.stdout
    sys.stdout = sys.stderr
    result, sent, returned = {}, [], False
    try:
        call = json.load(sys.stdin)
        if call.get("answer"):
            rehearse(call["answer"], sent)
        module = load(sys.argv[1])
        output = module.run(module.Input(**call["input"]))
        returned = True
        result["output"] = dataclasses.asdict(output)
        json.dumps(result, allow_nan=False)
    except BaseException as e:
        result = {"error": str(e) or type(e).__name__, "uncertain": returned or cut(e)}
    if sent:
        result["sent"] = sent
    json.dump(result, out, ensure_ascii=False)
    out.flush()


if sys.argv[1] == "--check":
    check(sys.argv[2])
else:
    main()
