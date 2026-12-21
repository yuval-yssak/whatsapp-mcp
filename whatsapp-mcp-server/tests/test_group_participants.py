"""get_group_participants: a live member list from the bridge's /api/group/participants."""

import pytest
import requests

import whatsapp

GROUP = "120363000000000001@g.us"


class DummyResponse:
    def __init__(self, status_code=200, payload=None, text=""):
        self.status_code = status_code
        self._payload = payload
        self.text = text

    def json(self):
        if self._payload is None:
            raise ValueError("no JSON")
        return self._payload


def _capture_post(monkeypatch, calls, response):
    def fake_post(url, json, headers=None):
        calls.append({"url": url, "json": json})
        if isinstance(response, Exception):
            raise response
        return response

    monkeypatch.setattr(whatsapp.requests, "post", fake_post)


def test_returns_bridge_payload(monkeypatch):
    payload = {
        "success": True,
        "group_jid": GROUP,
        "name": "Family",
        "participant_count": 1,
        "participants": [
            {"jid": "12025550001@s.whatsapp.net", "phone_number": "12025550001", "name": "Alice", "is_admin": True}
        ],
    }
    calls = []
    _capture_post(monkeypatch, calls, DummyResponse(payload=payload))

    result = whatsapp.get_group_participants(f" {GROUP} ")

    assert result == payload
    assert len(calls) == 1
    assert calls[0]["url"].endswith("/group/participants")
    assert calls[0]["json"] == {"group_jid": GROUP}


def test_surfaces_bridge_error_message(monkeypatch):
    error = {"success": False, "message": "failed to get group info: you're not participating in that group"}
    _capture_post(monkeypatch, [], DummyResponse(status_code=403, payload=error))

    result = whatsapp.get_group_participants(GROUP)

    assert result == {"success": False, "message": error["message"]}


def test_reports_plain_text_errors(monkeypatch):
    _capture_post(monkeypatch, [], DummyResponse(status_code=400, text="group_jid must be a group JID\n"))

    result = whatsapp.get_group_participants("12025550001@s.whatsapp.net")

    assert result["success"] is False
    assert "HTTP 400" in result["message"]
    assert "group_jid must be a group JID" in result["message"]


def test_reports_unreachable_bridge(monkeypatch):
    _capture_post(monkeypatch, [], requests.ConnectionError("refused"))

    result = whatsapp.get_group_participants(GROUP)

    assert result["success"] is False
    assert "Request error" in result["message"]


@pytest.mark.parametrize("group_jid", ["", "  ", None])
def test_requires_group_jid(monkeypatch, group_jid):
    calls = []
    _capture_post(monkeypatch, calls, DummyResponse(payload={}))

    result = whatsapp.get_group_participants(group_jid)

    assert result["success"] is False
    assert calls == []
