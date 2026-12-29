"""Regression tests for issue #3781.

The heartbeat picked a conductor's children by group name. The bridge now takes
the answer from ``supervised_by`` in ``list --json`` (the rule itself is Go,
session.ConductorSupervision) and falls back to the group rule for a row
without it.
"""

from __future__ import annotations

import pytest

import bridge
from .test_issue2348_heartbeat_unchanged_skip import _run_loop


def _row(title, group, status="waiting", **extra):
    return {"title": title, "group": group, "status": status, "path": "/src/" + title, **extra}


def test_child_in_another_group_wakes_its_conductor(monkeypatch, tmp_path):
    sent: list[str] = []
    rows = [
        _row("case", "Ops", supervised_by="ops"),
        _row("unrelated", "billing", supervised_by="ops"),
        _row("nested", "family/ops", status="error", supervised_by="ops"),
        _row("done", "billing", status="stopped", supervised_by="ops"),
        _row("old", "billing", supervised_by="ops", archived=True),
    ]
    per_tick = _run_loop(monkeypatch, tmp_path, [rows, rows], sent=sent)
    assert per_tick[0] > 0 and per_tick[1] == 0, per_tick
    assert "2 waiting, 0 running, 0 idle, 1 error, 1 stopped." in sent[0]
    assert "Waiting sessions: case (project: /src/case), unrelated (project: /src/unrelated)." in sent[0]
    assert "Error sessions: nested (project: /src/nested)." in sent[0]
    assert "old" not in sent[0]


def test_child_of_another_conductor_in_our_group_does_not_wake(monkeypatch, tmp_path):
    rows = [_row("theirs", "ops", supervised_by="billing"), _row("sub", "ops/billing", supervised_by="billing")]
    assert _run_loop(monkeypatch, tmp_path, [rows]) == [0]


@pytest.mark.parametrize("group,counted", [("ops", True), ("ops/sub", True), ("opsx", False), ("team/ops", False), ("", False), (None, False)])
def test_row_without_the_field_keeps_the_group_rule(monkeypatch, tmp_path, group, counted):
    per_tick = _run_loop(monkeypatch, tmp_path, [[_row("loose", group)]])
    assert (per_tick[0] > 0) is counted


def test_a_conductor_row_is_never_counted(monkeypatch, tmp_path):
    rows = [_row("conductor-b", "ops"), _row("renamed", "ops", conductor_name="b")]
    assert _run_loop(monkeypatch, tmp_path, [rows]) == [0]


def test_a_long_list_is_cut_and_names_what_is_new(monkeypatch, tmp_path):
    many = [_row(f"w{i:03d}", "x", supervised_by="ops") for i in range(200)]
    sent: list[str] = []
    _run_loop(monkeypatch, tmp_path, [many, many + [_row("zz-new", "x", supervised_by="ops")]], sent=sent)
    assert len(sent) == 2
    assert "200 waiting" in sent[0] and "w019 " in sent[0] and "w020 " not in sent[0]
    assert "and 180 more (see `agent-deck session children`)." in sent[0]
    assert "201 waiting" in sent[1] and "Waiting sessions: zz-new " in sent[1]
    assert all(len(m) < 2000 for m in sent), [len(m) for m in sent]


def test_limit_matches_the_go_tick():
    source = (bridge.Path(bridge.__file__).parent / "conductor_heartbeat_tick.go").read_text()
    assert f"const heartbeatListLimit = {bridge.HEARTBEAT_LIST_LIMIT}\n" in source


def test_supervised_title_and_new_error(monkeypatch, tmp_path):
    workers = [_row("conductor-billing", "billing", supervised_by="ops"),
               _row("🎙 conductor-billing", "billing", supervised_by="ops")]
    errors = [_row(f"a{i:02d}", "ops", "error") for i in range(20)]
    sent = []
    _run_loop(monkeypatch, tmp_path, [workers + errors + [_row("zz", "ops")],
                                      workers + errors + [_row("zz", "ops", "error")]], sent=sent)
    assert "conductor-billing (project:" in sent[0] and "🎙 conductor-billing" in sent[0]
    assert "Error sessions: zz " in sent[1]


def test_superseded_parent_hidden_from_list():
    rows = [_row("earlier-child", "billing", supervised_by="ops", parent_session_id="old-ops")]
    assert bridge._supervised_sessions(rows, "ops") == rows
    assert bridge._supervised_sessions(rows, "billing") == []
