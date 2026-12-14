"""ChaosLab 混沌实验业务检查探针（probe）。"""

from __future__ import annotations

import os
import time
import uuid

import pytest

from clients.auth import AuthClient
from clients.feed import FeedClient
from clients.post import PostClient
from config import NOTIFICATION_POLL_TIMEOUT
from probe_helpers import (
    cleanup_run_in_db,
    cleanup_users_in_db,
    connect_mysql,
    find_run_user_ids,
    get_db_utc_offset_seconds,
    parse_rfc3339,
    register_probe_user,
    should_retain_for_final,
    to_db_local_naive,
)

_PROBE_POLL_TIMEOUT = min(NOTIFICATION_POLL_TIMEOUT, 2.0)
_PROBE_POLL_INTERVAL = 0.15


def _poll_fast(predicate, timeout: float = _PROBE_POLL_TIMEOUT, interval: float = _PROBE_POLL_INTERVAL):
    deadline = time.time() + timeout
    last_result = None
    while time.time() < deadline:
        last_result = predicate()
        if last_result:
            return last_result
        time.sleep(interval)
    return last_result


def _hot_score(post: dict) -> int:
    return (
        int(post["like_count"]) * 3
        + int(post["favorite_count"]) * 5
        + int(post["comment_count"]) * 4
    )


@pytest.mark.probe
@pytest.mark.feed
def test_probe_hot_feed(anonymous_client):
    """验证热门流可读、按热度降序返回，且首条帖子详情可用（只读、零残留）。"""
    feed_resp = FeedClient(anonymous_client).hot(limit=20)
    assert feed_resp.ok, f"热门流查询失败: {feed_resp.status_code} {feed_resp.message}"

    items = (feed_resp.data or {}).get("items") or []
    assert len(items) > 0, "热门流为空，请确认已执行造数脚本"

    scores = []
    for item in items:
        for field in ("id", "title", "author_id", "like_count", "favorite_count", "comment_count"):
            assert field in item, f"热门流条目缺少字段 {field}"
        scores.append((_hot_score(item), int(item["id"])))

    assert scores == sorted(scores, reverse=True), f"热门流排序异常: {scores[:5]}"

    first_id = items[0]["id"]
    detail = PostClient(anonymous_client).get(first_id)
    assert detail.ok, f"帖子详情查询失败: {detail.status_code} {detail.message}"
    assert detail.data["id"] == first_id


@pytest.mark.probe
@pytest.mark.auth
def test_probe_auth_register_and_login(server_ready, anonymous_client):
    """验证注册、登录与 /api/me 鉴权链路，并在结束后彻底清理测试用户。"""
    user = register_probe_user(run_id=None)
    try:
        login_resp = AuthClient(anonymous_client).login(user.username, user.password)
        assert login_resp.ok, f"登录失败: {login_resp.status_code} {login_resp.message}"
        token = login_resp.data["token"]
        assert token
        assert login_resp.data["user"]["id"] == user.user_id

        anonymous_client.set_token(token)
        me_resp = AuthClient(anonymous_client).me()
        assert me_resp.ok, f"/api/me 查询失败: {me_resp.status_code} {me_resp.message}"
        assert me_resp.data["id"] == user.user_id
        assert me_resp.data["username"] == user.username
    finally:
        anonymous_client.set_token(None)
        user.http.close()
        cleanup_users_in_db([user.user_id])


@pytest.mark.probe
@pytest.mark.like
def test_probe_like_and_unlike(server_ready):
    """验证跨用户点赞、重复点赞幂等性及取消点赞；实验阶段保留跨用户点赞供 notify_final 审计。"""
    run_id = os.environ.get("CHAOSLAB_RUN_ID", "").strip() or None
    retain = should_retain_for_final()

    author = register_probe_user(run_id=run_id if retain else None)
    actor = register_probe_user(run_id=run_id if retain else None)
    post_cross_id = None
    post_self_id = None

    try:
        cross_resp = author.post.create(
            title=f"pc_{uuid.uuid4().hex[:6]}",
            content="chaos probe cross like",
        )
        assert cross_resp.ok, f"创建跨用户测试帖失败: {cross_resp.status_code} {cross_resp.message}"
        post_cross_id = cross_resp.data["id"]

        like_first = actor.interaction.like(post_cross_id)
        assert like_first.ok, f"点赞失败: {like_first.status_code} {like_first.message}"

        like_dup = actor.interaction.like(post_cross_id)
        assert like_dup.ok, f"重复点赞失败: {like_dup.status_code} {like_dup.message}"

        cross_detail = actor.post.get(post_cross_id)
        assert cross_detail.ok, f"查询帖子详情失败: {cross_detail.status_code} {cross_detail.message}"
        assert cross_detail.data["like_count"] == 1
        assert cross_detail.data["liked"] is True

        # 取消点赞验证放在作者自帖上，因为作者自赞不产生通知，不会干扰 notify_final 的通知计数。
        self_resp = author.post.create(
            title=f"ps_{uuid.uuid4().hex[:6]}",
            content="chaos probe self unlike",
        )
        assert self_resp.ok, f"创建自帖失败: {self_resp.status_code} {self_resp.message}"
        post_self_id = self_resp.data["id"]

        self_like = author.interaction.like(post_self_id)
        assert self_like.ok, f"自赞失败: {self_like.status_code} {self_like.message}"

        self_unlike = author.interaction.unlike(post_self_id)
        assert self_unlike.ok, f"取消点赞失败: {self_unlike.status_code} {self_unlike.message}"

        self_detail = author.post.get(post_self_id)
        assert self_detail.ok, f"查询自帖详情失败: {self_detail.status_code} {self_detail.message}"
        assert self_detail.data["like_count"] == 0
        assert self_detail.data["liked"] is False
    finally:
        if post_self_id is not None:
            try:
                author.post.delete(post_self_id)
            except Exception:
                pass
        if not retain and post_cross_id is not None:
            try:
                author.post.delete(post_cross_id)
            except Exception:
                pass
        author.http.close()
        actor.http.close()
        if not retain:
            cleanup_users_in_db([author.user_id, actor.user_id])


@pytest.mark.probe
@pytest.mark.notify
def test_probe_like_notification(server_ready):
    """验证点赞触发异步通知并出现在作者通知列表中。"""
    run_id = os.environ.get("CHAOSLAB_RUN_ID", "").strip() or None
    retain = should_retain_for_final()

    author = register_probe_user(run_id=run_id if retain else None)
    actor = register_probe_user(run_id=run_id if retain else None)
    post_id = None

    try:
        created = author.post.create(
            title=f"pn_{uuid.uuid4().hex[:6]}",
            content="chaos probe notify",
        )
        assert created.ok, f"发帖失败: {created.status_code} {created.message}"
        post_id = created.data["id"]

        liked = actor.interaction.like(post_id)
        assert liked.ok, f"点赞失败: {liked.status_code} {liked.message}"

        def find_notification():
            resp = author.notification.list(limit=20)
            if not resp.ok:
                return None
            items = (resp.data or {}).get("items") or []
            return next(
                (
                    item
                    for item in items
                    if item.get("type") == "like"
                    and item.get("actor_id") == actor.user_id
                    and item.get("post_id") == post_id
                ),
                None,
            )

        notif = _poll_fast(find_notification)
        assert notif is not None, "超时未收到点赞通知"
        assert notif["is_read"] is False

        unread = author.notification.unread_count()
        assert unread.ok, f"查询未读数失败: {unread.status_code} {unread.message}"
        assert unread.data["unread_count"] >= 1
    finally:
        if not retain and post_id is not None:
            try:
                author.post.delete(post_id)
            except Exception:
                pass
        author.http.close()
        actor.http.close()
        if not retain:
            cleanup_users_in_db([author.user_id, actor.user_id])


@pytest.mark.probe
@pytest.mark.notify_final
def test_notify_exactly_once(server_ready):
    """最终检查：断言本次实验每个跨用户点赞恰好对应 1 条通知，检查后清理本次实验数据。"""
    run_id = os.environ.get("CHAOSLAB_RUN_ID", "").strip()
    if not run_id:
        pytest.fail("缺少必要环境变量 CHAOSLAB_RUN_ID")

    raw_start = os.environ.get("CHAOSLAB_FAULT_START", "").strip()
    raw_end = os.environ.get("CHAOSLAB_FAULT_END", "").strip()
    if not raw_start or not raw_end:
        pytest.fail("缺少必要环境变量 CHAOSLAB_FAULT_START 或 CHAOSLAB_FAULT_END")

    try:
        fault_start = parse_rfc3339(raw_start, "CHAOSLAB_FAULT_START")
        fault_end = parse_rfc3339(raw_end, "CHAOSLAB_FAULT_END")
    except ValueError as exc:
        pytest.fail(str(exc))

    if fault_end < fault_start:
        pytest.fail(
            f"CHAOSLAB_FAULT_END ({raw_end}) 不能早于 CHAOSLAB_FAULT_START ({raw_start})"
        )

    keep_data = os.environ.get("CHAOSLAB_KEEP_DATA", "").lower() == "true"

    try:
        conn = connect_mysql()
        try:
            offset_seconds = get_db_utc_offset_seconds(conn)
            fault_start_db = to_db_local_naive(fault_start, offset_seconds)
            fault_end_db = to_db_local_naive(fault_end, offset_seconds)
            if "." not in raw_end:
                fault_end_db = fault_end_db.replace(microsecond=999999)

            user_ids = find_run_user_ids(conn, run_id)
            assert user_ids, f"未找到 run_id={run_id!r} 对应的探针用户数据"

            placeholders = ", ".join(["%s"] * len(user_ids))
            with conn.cursor() as cur:
                cur.execute(
                    f"""
                    SELECT l.id AS like_id, l.user_id AS actor_id, l.post_id, l.created_at, p.author_id
                    FROM likes l
                    JOIN posts p ON p.id = l.post_id
                    WHERE l.user_id IN ({placeholders}) AND p.author_id != l.user_id
                    ORDER BY l.id ASC
                    """,
                    user_ids,
                )
                likes = cur.fetchall()

            assert likes, f"run_id={run_id!r} 在 likes 表中无跨用户点赞记录"

            in_fault_window = [
                row for row in likes if fault_start_db <= row["created_at"] <= fault_end_db
            ]

            def inspect_counts():
                missing = []
                duplicates = []
                with conn.cursor() as cur:
                    for row in likes:
                        cur.execute(
                            """
                            SELECT COUNT(*) AS cnt
                            FROM notifications
                            WHERE user_id = %s AND actor_id = %s AND type = 'like' AND post_id = %s
                            """,
                            (row["author_id"], row["actor_id"], row["post_id"]),
                        )
                        cnt = int(cur.fetchone()["cnt"])
                        if cnt == 0:
                            missing.append(row)
                        elif cnt > 1:
                            duplicates.append((row, cnt))
                conn.commit()
                return missing, duplicates

            missing, duplicates = inspect_counts()
            if duplicates:
                pytest.fail(
                    f"检测到重复点赞通知 (expected=1, total_likes={len(likes)}, "
                    f"fault_window_likes={len(in_fault_window)}): {duplicates}"
                )

            if missing:
                deadline = time.time() + _PROBE_POLL_TIMEOUT
                while missing and not duplicates and time.time() < deadline:
                    time.sleep(0.2)
                    missing, duplicates = inspect_counts()

            assert not duplicates, (
                f"检测到重复点赞通知 (expected=1, total_likes={len(likes)}, "
                f"fault_window_likes={len(in_fault_window)}): {duplicates}"
            )
            assert not missing, (
                f"检测到点赞通知丢失 (expected=1, missing={len(missing)}/{len(likes)}, "
                f"fault_window_likes={len(in_fault_window)}, window=[{raw_start}, {raw_end}]): "
                f"{missing}"
            )
        finally:
            conn.close()
    finally:
        if not keep_data:
            cleanup_run_in_db(run_id)
