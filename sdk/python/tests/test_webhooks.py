import hashlib
import hmac

import pytest

from ship_sdk import WebhookVerificationError, verify_webhook
from ship_sdk.webhooks import sign

SECRET = "whsec_test"
BODY = b'{"id":"evt_1","type":"sandbox.ready","sandbox":{"id":"sb_1"}}'


def test_valid_signature():
    header = sign(SECRET, BODY, timestamp=1000)
    payload = verify_webhook(SECRET, BODY, header, now=1100)
    assert payload["type"] == "sandbox.ready"


def test_known_vector():
    mac = hmac.new(SECRET.encode(), b"1000." + BODY, hashlib.sha256).hexdigest()
    assert verify_webhook(SECRET, BODY, f"t=1000,v1={mac}", now=1000)["id"] == "evt_1"


def test_rotation_multiple_signatures():
    good = sign(SECRET, BODY, timestamp=1000).split("v1=")[1]
    header = f"t=1000,v1={'0' * 64},v1={good}"
    assert verify_webhook(SECRET, BODY, header, now=1000)


@pytest.mark.parametrize("header", ["", "t=abc,v1=00", "v1=00", "t=1000"])
def test_malformed(header):
    with pytest.raises(WebhookVerificationError):
        verify_webhook(SECRET, BODY, header, now=1000)


def test_wrong_secret_and_tampered_body():
    header = sign(SECRET, BODY, timestamp=1000)
    with pytest.raises(WebhookVerificationError):
        verify_webhook("whsec_other", BODY, header, now=1000)
    with pytest.raises(WebhookVerificationError):
        verify_webhook(SECRET, BODY + b" ", header, now=1000)


def test_stale_timestamp():
    header = sign(SECRET, BODY, timestamp=1000)
    with pytest.raises(WebhookVerificationError, match="tolerance"):
        verify_webhook(SECRET, BODY, header, now=1000 + 301)
    assert verify_webhook(SECRET, BODY, header, now=5000, tolerance=0)
