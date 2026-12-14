"""混沌实验 probe 检查的辅助工具：run 标识生成、时间窗解析与数据库清理。"""

from __future__ import annotations

import hashlib
import os
import re
import uuid
from datetime import datetime, timedelta, timezone
from typing import Optional, Sequence

import pymysql

from clients.auth import AuthClient
from clients.base import BaseClient
from clients.comment import CommentClient
from clients.feed import FeedClient
from clients.follow import FollowClient
from clients.interaction import InteractionClient
from clients.notification import NotificationClient
from clients.post import PostClient
from clients.upload import UploadClient
from config import DEFAULT_PASSWORD, get_mysql_config
from conftest import TestUser

_RFC3339_RE = re.compile(
    r"^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})$"
)


def run_prefix(run_id: str) -> str:
    """生成固定 9 字符前缀 c_<6hex>_，兼容后端 3~12 字符用户名限制。"""
    digest = hashlib.sha1(run_id.encode("utf-8")).hexdigest()[:6]
    return f"c_{digest}_"


def run_bio_tag(run_id: str) -> str:
    """生成写入 users.bio 的精确 run 标识（不超过 255 字节）。"""
    return f"chaos:{run_id}"[:255]


def generate_probe_username(run_id: Optional[str]) -> str:
    """生成 12 字符用户名；跨进程并发调用不碰撞。"""
    if run_id:
        return f"{run_prefix(run_id)}{uuid.uuid4().hex[:3]}"
    return f"p_{uuid.uuid4().hex[:10]}"


def should_retain_for_final() -> bool:
    """实验运行阶段（baseline/fault/recovery）保留数据供 notify_final 审计。"""
    run_id = os.environ.get("CHAOSLAB_RUN_ID", "").strip()
    phase = os.environ.get("CHAOSLAB_PHASE", "").strip().lower()
    return bool(run_id and phase in {"baseline", "fault", "recovery"})


def register_probe_user(run_id: Optional[str] = None) -> TestUser:
    """通过 HTTP 注册探针用户；若指定 run_id 则把 run 标识写入 bio。"""
    http = BaseClient()
    auth = AuthClient(http)
    try:
        resp = None
        username = ""
        nickname = ""
        for _ in range(3):
            username = generate_probe_username(run_id)
            nickname = f"n_{username[-6:]}"
            resp = auth.register(username, DEFAULT_PASSWORD, nickname)
            if resp.ok:
                break
            if resp.status_code != 409:
                break

        assert resp is not None and resp.ok, (
            f"探针用户注册失败: {getattr(resp, 'status_code', None)} "
            f"{getattr(resp, 'message', '')}"
        )

        token = resp.data["token"]
        user_id = resp.data["user"]["id"]
        http.set_token(token)

        if run_id:
            bio_resp = auth.update_me(bio=run_bio_tag(run_id))
            assert bio_resp.ok, (
                f"写入探针用户 bio 失败: {bio_resp.status_code} {bio_resp.message}"
            )

        return TestUser(
            username=username,
            password=DEFAULT_PASSWORD,
            nickname=nickname,
            user_id=user_id,
            token=token,
            http=http,
            auth=AuthClient(http),
            post=PostClient(http),
            interaction=InteractionClient(http),
            follow=FollowClient(http),
            feed=FeedClient(http),
            notification=NotificationClient(http),
            comment=CommentClient(http),
            upload=UploadClient(http),
        )
    except Exception:
        http.close()
        raise


def parse_rfc3339(value: str, env_name: str) -> datetime:
    """严格解析带时区的 RFC3339 时间字符串。"""
    raw = (value or "").strip()
    if not raw or not _RFC3339_RE.match(raw):
        raise ValueError(f"环境变量 {env_name} 不是合法的 RFC3339 时间: {value!r}")
    normalized = raw.replace("t", "T").replace("z", "Z")
    if normalized.endswith("Z"):
        normalized = normalized[:-1] + "+00:00"
    dt = datetime.fromisoformat(normalized)
    if dt.tzinfo is None:
        raise ValueError(f"环境变量 {env_name} 缺少时区信息: {value!r}")
    return dt


def connect_mysql():
    """建立到 DevFlow MySQL 的连接。"""
    cfg = get_mysql_config()
    return pymysql.connect(
        host=cfg["host"],
        port=cfg["port"],
        user=cfg["user"],
        password=cfg["password"],
        database=cfg["database"],
        charset="utf8mb4",
        autocommit=False,
        cursorclass=pymysql.cursors.DictCursor,
        connect_timeout=5,
        read_timeout=5,
        write_timeout=5,
    )


def get_db_utc_offset_seconds(conn) -> int:
    """查询 MySQL 当前会话时区相对 UTC 的秒偏移量。"""
    with conn.cursor() as cur:
        cur.execute("SELECT TIMESTAMPDIFF(SECOND, UTC_TIMESTAMP(), NOW()) AS offset_seconds")
        row = cur.fetchone()
    return int(row["offset_seconds"]) if row and row["offset_seconds"] is not None else 0


def to_db_local_naive(dt: datetime, offset_seconds: int) -> datetime:
    """将带时区的 datetime 转换为 MySQL DATETIME(6) 对应的本地 naive datetime。"""
    utc_dt = dt.astimezone(timezone.utc)
    return (utc_dt + timedelta(seconds=offset_seconds)).replace(tzinfo=None)


def cleanup_users_in_db(user_ids: Sequence[int]) -> None:
    """按外键/引用关系清理指定探针用户及其关联业务数据，避免测试残留。"""
    ids = [int(uid) for uid in user_ids if uid]
    if not ids:
        return

    placeholders = ", ".join(["%s"] * len(ids))
    conn = connect_mysql()
    try:
        with conn.cursor() as cur:
            cur.execute(f"SELECT id FROM posts WHERE author_id IN ({placeholders})", ids)
            post_ids = [int(row["id"]) for row in cur.fetchall()]

            if post_ids:
                post_ph = ", ".join(["%s"] * len(post_ids))
                cur.execute(
                    f"DELETE FROM notifications WHERE user_id IN ({placeholders}) OR actor_id IN ({placeholders}) OR post_id IN ({post_ph})",
                    ids + ids + post_ids,
                )
                cur.execute(
                    f"DELETE FROM likes WHERE user_id IN ({placeholders}) OR post_id IN ({post_ph})",
                    ids + post_ids,
                )
                cur.execute(
                    f"DELETE FROM favorites WHERE user_id IN ({placeholders}) OR post_id IN ({post_ph})",
                    ids + post_ids,
                )
                cur.execute(
                    f"DELETE FROM comments WHERE user_id IN ({placeholders}) OR post_id IN ({post_ph})",
                    ids + post_ids,
                )
            else:
                cur.execute(
                    f"DELETE FROM notifications WHERE user_id IN ({placeholders}) OR actor_id IN ({placeholders})",
                    ids + ids,
                )
                cur.execute(f"DELETE FROM likes WHERE user_id IN ({placeholders})", ids)
                cur.execute(f"DELETE FROM favorites WHERE user_id IN ({placeholders})", ids)
                cur.execute(f"DELETE FROM comments WHERE user_id IN ({placeholders})", ids)

            cur.execute(
                f"DELETE FROM follows WHERE follower_id IN ({placeholders}) OR followee_id IN ({placeholders})",
                ids + ids,
            )
            cur.execute(f"DELETE FROM posts WHERE author_id IN ({placeholders})", ids)
            cur.execute(f"DELETE FROM users WHERE id IN ({placeholders})", ids)
        conn.commit()
    except Exception:
        conn.rollback()
        raise
    finally:
        conn.close()


def find_run_user_ids(conn, run_id: str) -> list[int]:
    """根据 username 前缀与 bio 精确查找指定 run_id 创建的全部探针用户 ID。"""
    prefix_like = f"{run_prefix(run_id)}%"
    bio_tag = run_bio_tag(run_id)
    with conn.cursor() as cur:
        cur.execute(
            "SELECT id FROM users WHERE username LIKE %s AND bio = %s ORDER BY id ASC",
            (prefix_like, bio_tag),
        )
        return [int(row["id"]) for row in cur.fetchall()]


def cleanup_run_in_db(run_id: str) -> int:
    """清理指定 run_id 创建的全部测试数据，返回清理的用户数。"""
    conn = connect_mysql()
    try:
        user_ids = find_run_user_ids(conn, run_id)
    finally:
        conn.close()

    if user_ids:
        cleanup_users_in_db(user_ids)
    return len(user_ids)
