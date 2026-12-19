"""talos_ui_remote.py -- `dashboard.remote` (#1583): the dashboard's second,
read-only listener, for a Cloudflare Tunnel behind Cloudflare Access.

Two pieces, both stdlib only:

- config(user, local_port): the user-level file's `dashboard.remote`, checked.
  None when unset; ValueError("dashboard.remote ...") on a value the server
  must not start with.
- Gate: the check every request on the remote socket passes first. A request
  carries one Cloudflare Access JWT in `Cf-Access-Jwt-Assertion`; the gate
  answers 200 only for an RS256 token signed by a key of the team's certs, with
  `aud` holding remote.aud, `iss` the team's own URL, `exp` in the future (60 s
  of skew) and an `email` in remote.emails (case-insensitive). Anything else is
  403, and 503 when there is no `openssl` to check a signature with. It fails
  closed: a token it cannot read, a key set it cannot fetch and a key it does
  not know are all 403.

The signature is checked by the `openssl` CLI against a PEM built here from the
JWK's `n` and `e`, so there is no new Python dependency. The certs are kept for
at most an hour and fetched again at most once a minute for an unknown `kid`.
"""

import base64
import json
import os
import re
import shutil
import subprocess
import tempfile
import threading
import time
import urllib.request

HEADER = "Cf-Access-Jwt-Assertion"
MAX_TOKEN = 16384
SKEW_S = 60
CERTS_TTL_S = 3600
REFETCH_S = 60
FETCH_TIMEOUT_S = 10
MAX_CERTS = 1 << 20
TEAM_RE = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\Z")
RSA_OID = bytes.fromhex("06092a864886f70d0101010500")  # rsaEncryption, NULL


def _port(value):
    if isinstance(value, int) and not isinstance(value, bool) and 1024 <= value <= 65535:
        return value
    raise ValueError("dashboard.remote.port must be an integer 1024-65535")


def config(user, local_port):
    """The checked `dashboard.remote` of the user-level mapping, or None when it
    is unset: {"port", "team", "aud", "emails" (lowercase), "certs_url", "issuer"}."""
    section = user.get("dashboard") if isinstance(user, dict) else None
    remote = section.get("remote") if isinstance(section, dict) else None
    if remote is None:
        return None
    if not isinstance(remote, dict):
        raise ValueError("dashboard.remote must be a mapping")
    port = _port(remote.get("port"))
    if port == local_port:
        raise ValueError("dashboard.remote.port must differ from dashboard.port")
    team, aud, emails = remote.get("team"), remote.get("aud"), remote.get("emails")
    if not isinstance(team, str) or not TEAM_RE.match(team):
        raise ValueError("dashboard.remote.team must be the Access team name")
    if not isinstance(aud, str) or not aud.strip():
        raise ValueError("dashboard.remote.aud must be the Access application's AUD tag")
    if not isinstance(emails, list) or not emails \
            or not all(isinstance(e, str) and e.strip() for e in emails):
        raise ValueError("dashboard.remote.emails must be a non-empty list of addresses")
    issuer = "https://%s.cloudflareaccess.com" % team
    certs_url = remote.get("certs_url", issuer + "/cdn-cgi/access/certs")
    if not isinstance(certs_url, str) or not certs_url.startswith(("https://", "file://")):
        raise ValueError("dashboard.remote.certs_url must be an https:// or file:// URL")
    return {"port": port, "team": team, "aud": aud.strip(), "issuer": issuer, "certs_url": certs_url,
            "emails": frozenset(e.strip().lower() for e in emails)}


def _b64(text):
    """base64url without padding, as a JWT writes it; ValueError on anything else."""
    if not isinstance(text, str) or not re.match(r"[A-Za-z0-9_-]*\Z", text):
        raise ValueError("not base64url")
    return base64.urlsafe_b64decode(text + "=" * (-len(text) % 4))


def _der(tag, body):
    """One DER element: the tag, its definite length, the body."""
    n = len(body)
    if n < 0x80:
        return bytes([tag, n]) + body
    width = (n.bit_length() + 7) // 8
    return bytes([tag, 0x80 | width]) + n.to_bytes(width, "big") + body


def _der_int(raw):
    raw = raw.lstrip(b"\0") or b"\0"
    return _der(0x02, (b"\0" + raw) if raw[0] & 0x80 else raw)


def pem_of(jwk):
    """The PEM SubjectPublicKeyInfo of an RSA JWK; ValueError when it is not one."""
    if not isinstance(jwk, dict) or jwk.get("kty") != "RSA":
        raise ValueError("not an RSA key")
    n, e = _b64(jwk.get("n")), _b64(jwk.get("e"))
    if len(n) < 256 or not e:  # 2048 bits at least
        raise ValueError("weak or empty key")
    rsa = _der(0x30, _der_int(n) + _der_int(e))
    spki = _der(0x30, _der(0x30, RSA_OID) + _der(0x03, b"\0" + rsa))
    body = base64.encodebytes(spki).decode("ascii")
    return "-----BEGIN PUBLIC KEY-----\n%s-----END PUBLIC KEY-----\n" % body


class Gate:
    """The remote socket's check. check(values) -> 200, 403 or 503."""

    def __init__(self, remote, openssl=None, now=time.time):
        self.remote = remote
        self.openssl = openssl if openssl is not None else shutil.which("openssl")
        self.now = now
        self.lock = threading.Lock()
        self.keys, self.fetched, self.tried = {}, None, None

    def _fetch(self):
        """Read the key set into self.keys; on any failure keep what there was."""
        self.tried = time.monotonic()
        opener = urllib.request.build_opener()
        with opener.open(self.remote["certs_url"], timeout=FETCH_TIMEOUT_S) as reply:
            data = json.loads(reply.read(MAX_CERTS + 1)[:MAX_CERTS].decode("utf-8"))
        keys = {}
        for jwk in data.get("keys", []) if isinstance(data, dict) else []:
            try:
                if isinstance(jwk.get("kid"), str) and jwk.get("alg", "RS256") == "RS256":
                    keys[jwk["kid"]] = pem_of(jwk)
            except (ValueError, AttributeError):
                continue
        self.keys, self.fetched = keys, time.monotonic()

    def key(self, kid):
        """The PEM of `kid`, or None: a key set is kept for at most an hour, and
        fetched again at most once a minute for a kid it lacks."""
        with self.lock:
            now = time.monotonic()
            if self.fetched is not None and now - self.fetched > CERTS_TTL_S:
                self.keys, self.fetched = {}, None
            if kid not in self.keys and (self.tried is None or now - self.tried >= REFETCH_S):
                try:
                    self._fetch()
                except Exception:  # fail closed: a key set that cannot be read holds no key
                    pass
            return self.keys.get(kid)

    def verify(self, pem, data, sig):
        with tempfile.TemporaryDirectory(prefix="talos-remote.") as box:
            key_path, sig_path = os.path.join(box, "key.pem"), os.path.join(box, "sig")
            with open(key_path, "w", encoding="ascii") as handle:
                handle.write(pem)
            with open(sig_path, "wb") as handle:
                handle.write(sig)
            try:
                done = subprocess.run([self.openssl, "dgst", "-sha256", "-verify", key_path, "-signature", sig_path],
                                      input=data, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10)
            except (OSError, subprocess.SubprocessError):
                return False
        return done.returncode == 0 and done.stdout.strip() == b"Verified OK"

    def claims_ok(self, claims):
        remote, now = self.remote, self.now()
        aud = claims.get("aud")
        auds = aud if isinstance(aud, list) else [aud]
        exp, nbf, email = claims.get("exp"), claims.get("nbf", 0), claims.get("email")
        number = (int, float)
        return (remote["aud"] in auds and claims.get("iss") == remote["issuer"]
                and isinstance(exp, number) and not isinstance(exp, bool) and exp + SKEW_S > now
                and isinstance(nbf, number) and nbf - SKEW_S <= now
                and isinstance(email, str) and email.strip().lower() in remote["emails"])

    def check(self, values):
        if not self.openssl:
            return 503
        if len(values) != 1 or len(values[0]) > MAX_TOKEN:
            return 403
        try:
            head, body, sig = values[0].strip().split(".")
            header, claims = json.loads(_b64(head)), json.loads(_b64(body))
            if not isinstance(header, dict) or not isinstance(claims, dict) \
                    or header.get("alg") != "RS256" or not isinstance(header.get("kid"), str):
                return 403
            signature = _b64(sig)
        except ValueError:  # a bad split, base64 or JSON
            return 403
        if not self.claims_ok(claims):
            return 403
        pem = self.key(header["kid"])
        if pem is None or not self.verify(pem, ("%s.%s" % (head, body)).encode("ascii"), signature):
            return 403
        return 200
