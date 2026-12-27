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


def main():
    out = sys.stdout
    sys.stdout = sys.stderr
    result, sent = {}, []
    try:
        call = json.load(sys.stdin)
        if call.get("answer"):
            rehearse(call["answer"], sent)
        module = load(sys.argv[1])
        result["output"] = dataclasses.asdict(module.run(module.Input(**call["input"])))
        json.dumps(result, allow_nan=False)
    except BaseException as e:
        result = {"error": str(e) or type(e).__name__}
    if sent:
        result["sent"] = sent
    json.dump(result, out, ensure_ascii=False)
    out.flush()


if sys.argv[1] == "--check":
    check(sys.argv[2])
else:
    main()
