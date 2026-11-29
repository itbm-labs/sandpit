#!/usr/bin/env python3
"""Make the Amazon Bedrock SigV4 test vectors in this folder.

botocore is the reference. For each case, the script:

1. Makes the request with a real botocore client for bedrock-runtime, and
   stops it before it goes to the network. botocore escapes the path (for
   example ":" in a model ID becomes %3A, and "/" in an ARN becomes %2F),
   builds the query and the body, and chooses the region and the signing
   name.
2. Makes the request that the guest sends: the same request with
   placeholder auth headers, and sometimes with an unusual encoding.
3. Signs the expected request again with botocore SigV4Auth, with only the
   headers that the Sandpit signer signs: content-type, host, x-amz-date
   and x-amz-security-token.

sigv4_test.go reads the JSON files and compares the Sandpit signer with
them. The script does not use the network. Run it by hand when a case
changes, and commit the JSON files:

    python3 -m venv /tmp/sigv4-venv
    /tmp/sigv4-venv/bin/pip install botocore
    /tmp/sigv4-venv/bin/python3 gen_vectors.py

The credentials are the example values of the AWS documentation. They are
not real keys. The model IDs are made up, with the same form as real ones.
"""

import json
import os
from urllib.parse import quote, unquote_to_bytes, urlsplit

import botocore
import botocore.session
from botocore.auth import SigV4Auth
from botocore.awsrequest import AWSRequest
from botocore.config import Config
from botocore.credentials import Credentials
from botocore.utils import normalize_url_path

HERE = os.path.dirname(os.path.abspath(__file__))

KEY_ID = "AKIAIOSFODNN7EXAMPLE"
SECRET = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
TOKEN = "IQoJb3JpZ2luX2VjEXAMPLE//////////wEaCXVzLWVhc3QtMSJHMEUCIQDEXAMPLE+TOKEN="

# The placeholders that a guest has, and the auth headers that a guest SDK
# makes with them. The signer must remove all of them.
GUEST_KEY = "AKIASANDPITEx4mpleEx4mpleEx4mpleEx4mpleEx"
GUEST_AUTH = (
    "AWS4-HMAC-SHA256 Credential=" + GUEST_KEY + "/20000101/us-east-1/bedrock/aws4_request, "
    "SignedHeaders=host;x-amz-date, Signature=" + "0" * 64
)
GUEST_DATE = "20000101T000000Z"
GUEST_TOKEN = "sandpit-guest-token-placeholder"


class _Stop(Exception):
    pass


def _text(v):
    return v.decode() if isinstance(v, bytes) else v


def capture(region, op, params, fips=False):
    """Return the request that botocore sends for one operation."""
    session = botocore.session.get_session()
    client = session.create_client(
        "bedrock-runtime",
        region_name=region,
        aws_access_key_id=KEY_ID,
        aws_secret_access_key=SECRET,
        config=Config(use_fips_endpoint=fips),
    )
    got = {}

    def before_send(request, **kwargs):
        got["request"] = request
        raise _Stop()

    client.meta.events.register("before-send", before_send)
    try:
        getattr(client, op)(**params)
    except _Stop:
        pass
    req = got["request"]
    headers = {k: _text(v) for k, v in req.headers.items()}
    # Credential=<key>/<date>/<region>/<service>/aws4_request
    cred = headers["Authorization"].split("Credential=", 1)[1].split(",", 1)[0]
    _, _, sign_region, service, _ = cred.split("/")
    body = req.body or b""
    if isinstance(body, str):
        body = body.encode()
    return {
        "method": req.method,
        "url": req.url,
        "headers": headers,
        "body": body,
        "region": sign_region,
        "service": service,
    }


def sign(method, url, body, content_type, token, region, service, timestamp):
    """Sign with botocore, with the headers of the Sandpit signer only."""
    headers = {"Content-Type": content_type} if content_type else {}
    req = AWSRequest(method=method, url=url, data=body, headers=headers)
    auth = SigV4Auth(Credentials(KEY_ID, SECRET, token or None), service, region)
    req.context["timestamp"] = timestamp
    auth._modify_request_before_signing(req)
    names = sorted(auth.headers_to_sign(req))
    want = ["content-type"] if content_type else []
    want += ["host", "x-amz-date"] + (["x-amz-security-token"] if token else [])
    assert names == want, names
    canonical = auth.canonical_request(req)
    to_sign = auth.string_to_sign(req, canonical)
    signature = auth.signature(to_sign, req)
    auth._inject_signature_to_request(req, signature)
    out = {"Authorization": _text(req.headers["Authorization"]), "X-Amz-Date": timestamp}
    if token:
        out["X-Amz-Security-Token"] = token
    if content_type:
        out["Content-Type"] = " ".join(content_type.split())
    return out, canonical, to_sign


def strict_path(path):
    """Return the path in the form that the Sandpit signer sends: each
    segment decoded, then escaped with only A-Z, a-z, 0-9, "-", "_", "."
    and "~" kept."""
    return "/".join(quote(unquote_to_bytes(seg), safe="") for seg in path.split("/"))


def vector(name, description, region, op, params, timestamp, token="", fips=False,
           guest_target=None, extra_query=""):
    got = capture(region, op, params, fips=fips)
    assert got["service"] == "bedrock", got["service"]
    parts = urlsplit(got["url"])
    host = parts.netloc
    # The region of the signature is the region label of the host.
    assert host.split(".")[1] == got["region"], (host, got["region"])

    target = parts.path + ("?" + parts.query if parts.query else "")
    content_type = got["headers"].get("Content-Type", "")

    # The path that the signer sends. It must be the botocore path, apart
    # from empty and "." segments, which only the canonical URI removes.
    guest_path = (guest_target or target).split("?", 1)[0]
    want_path = strict_path(guest_path)
    assert normalize_url_path(want_path) == normalize_url_path(parts.path), (want_path, parts.path)
    # The query that the signer sends: the botocore query in sorted order.
    probe = AWSRequest(method=got["method"], url=got["url"])
    q = SigV4Auth(None, "bedrock", region).canonical_query_string(probe)
    want_target = want_path + ("?" + q if q else "")
    want_headers, canonical, to_sign = sign(
        got["method"], "https://" + host + want_target, got["body"], content_type,
        token, got["region"], got["service"], timestamp)

    guest = guest_target or target
    if extra_query:
        guest += ("&" if "?" in guest else "?") + extra_query
    headers = [["Host", host]]
    if content_type:
        headers.append(["Content-Type", content_type])
    if "Accept" in got["headers"]:
        headers.append(["Accept", got["headers"]["Accept"]])
    headers += [
        ["User-Agent", "guest-sdk/1.0"],
        ["X-Amz-Date", GUEST_DATE],
        ["X-Amz-Security-Token", GUEST_TOKEN],
        ["X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD"],
        ["Authorization", GUEST_AUTH],
    ]
    v = {
        "name": name,
        "description": description,
        "generator": "botocore " + botocore.__version__,
        "destination": host + ":443",
        "time": timestamp,
        "access_key_id": KEY_ID,
        "secret_access_key": SECRET,
        "session_token": token,
        "request": {
            "method": got["method"],
            "target": guest,
            "headers": headers,
            "body": got["body"].decode(),
        },
        "want": {
            "target": want_target,
            "headers": want_headers,
            "canonical_request": canonical,
            "string_to_sign": to_sign,
        },
    }
    path = os.path.join(HERE, name + ".json")
    with open(path, "w") as f:
        json.dump(v, f, indent=2)
        f.write("\n")
    print("wrote", path)


def main():
    vector(
        "invoke-model-colon",
        "InvokeModel with a model ID that has ':' (%3A in the path).",
        "us-east-1", "invoke_model",
        {"modelId": "example.text-model-v1:0",
         "body": b'{"max_tokens":16,"messages":[{"role":"user","content":"Hi"}]}',
         "contentType": "application/json", "accept": "application/json"},
        "20240115T103000Z")
    vector(
        "converse-profile-arn",
        "Converse with an inference profile ARN as the model ID: ':' and '/' (%3A and %2F) in one path segment, and a session token.",
        "us-west-2", "converse",
        {"modelId": "arn:aws:bedrock:us-west-2:111122223333:inference-profile/us.example.text-model-v2:0",
         "messages": [{"role": "user", "content": [{"text": "Hello, world"}]}],
         "inferenceConfig": {"maxTokens": 32}},
        "20250301T000000Z", token=TOKEN)
    vector(
        "invoke-stream-fips",
        "InvokeModelWithResponseStream on a FIPS host, with extra spaces in Content-Type and a session token.",
        "us-east-1", "invoke_model_with_response_stream",
        {"modelId": "example.stream-model-v1",
         "body": b'{"inputText":"Hi"}',
         "contentType": "application/json;   charset=utf-8", "accept": "application/json"},
        "20241231T235959Z", token=TOKEN, fips=True)
    vector(
        "list-async-query",
        "ListAsyncInvokes with a query in another order, values to escape, and query auth parameters that the signer removes.",
        "eu-central-1", "list_async_invokes",
        {"maxResults": 10, "nextToken": "a+b/c= d~e", "statusEquals": "InProgress", "sortBy": "SubmissionTime"},
        "20240601T120000Z",
        guest_target="/async-invoke?statusEquals=InProgress&sortBy=SubmissionTime&nextToken=a%2Bb%2Fc%3D%20d~e&maxResults=10",
        extra_query="X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=" + GUEST_KEY +
        "%2F20000101%2Fus-east-1%2Fbedrock%2Faws4_request&x-amz-signature=" + "0" * 64 +
        "&X-Amz-SignedHeaders=host&X-Amz-Expires=300&X-Amz-Date=" + GUEST_DATE +
        "&X-Amz-Security-Token=" + GUEST_TOKEN)
    vector(
        "get-async-raw-colon",
        "GetAsyncInvoke with an ARN in the path. The guest sends ':' with no escape and '%2f' in lower case; the signer sends the botocore form.",
        "eu-west-1", "get_async_invoke",
        {"invocationArn": "arn:aws:bedrock:eu-west-1:111122223333:async-invoke/abc123def"},
        "20240229T080910Z",
        guest_target="/async-invoke/arn:aws:bedrock:eu-west-1:111122223333:async-invoke%2fabc123def")
    vector(
        "count-tokens-dot-segments",
        "CountTokens with an empty and a '.' path segment. The signer keeps them in the path, and removes them in the canonical URI, as botocore does.",
        "ap-southeast-2", "count_tokens",
        {"modelId": "example.text-model-v1:0",
         "input": {"converse": {"messages": [{"role": "user", "content": [{"text": "Count"}]}]}}},
        "20250704T010203Z",
        guest_target="/model//example.text-model-v1%3A0/./count-tokens")


if __name__ == "__main__":
    main()
