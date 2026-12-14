#!/usr/bin/env python3
"""幂等造数据脚本：通过 HTTP API 创建 50 个用户、500 篇帖子及随机点赞/关注。"""

from __future__ import annotations

import os
import random
import sys
import threading
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import dataclass
from typing import Any, Dict, List, Optional, Tuple

import requests


BASE_URL = (
    os.environ.get("BASE_URL")
    or os.environ.get("DEVFLOW_BASE_URL")
    or "http://127.0.0.1:8080"
).rstrip("/")
SEED_USERS = int(os.environ.get("SEED_USERS", "50"))
SEED_POSTS_PER_USER = int(os.environ.get("SEED_POSTS_PER_USER", "10"))
SEED_FOLLOWS_PER_USER = int(os.environ.get("SEED_FOLLOWS_PER_USER", "5"))
SEED_PASSWORD = os.environ.get("SEED_PASSWORD", "devflow123")
SEED_WORKERS = int(os.environ.get("SEED_WORKERS", "6"))
REQUEST_TIMEOUT = float(os.environ.get("DEVFLOW_TIMEOUT", "10"))
RANDOM_SEED = int(os.environ.get("SEED_RANDOM_SEED", "42"))

_TAG_POOL = [
    "Go,后端,并发",
    "MySQL,索引,事务",
    "Redis,缓存,Feed",
    "RabbitMQ,异步,幂等",
    "Docker,Compose,运维",
    "ChaosLab,稳定性,可观测性",
]

_thread_local = threading.local()


def _get_session() -> requests.Session:
    sess = getattr(_thread_local, "session", None)
    if sess is None:
        sess = requests.Session()
        _thread_local.session = sess
    return sess


def _request(
    method: str,
    path: str,
    *,
    token: Optional[str] = None,
    json: Any = None,
    params: Optional[dict] = None,
) -> Tuple[int, dict]:
    headers = {}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    resp = _get_session().request(
        method=method,
        url=f"{BASE_URL}{path}",
        headers=headers,
        json=json,
        params=params,
        timeout=REQUEST_TIMEOUT,
    )
    body = {}
    if resp.content:
        try:
            parsed = resp.json()
            if isinstance(parsed, dict):
                body = parsed
        except ValueError:
            body = {}
    return resp.status_code, body


@dataclass
class SeedAccount:
    index: int
    username: str
    nickname: str
    user_id: int
    token: str
    created: bool


@dataclass
class SeedPostItem:
    post_id: int
    author_id: int
    title: str
    created: bool


def check_target_environment() -> None:
    status, body = _request("GET", "/healthz")
    if status != 200 or body.get("code") != 0:
        raise RuntimeError(f"目标服务 /healthz 不可用: status={status}, body={body}")
    data = body.get("data") or {}
    if data.get("app") != "devflow":
        raise RuntimeError(f"目标服务不是 DevFlow: {data}")
    if str(data.get("env", "")).lower() == "prod":
        raise RuntimeError("拒绝向 prod 环境写入种子数据")


def ensure_user(index: int) -> SeedAccount:
    username = f"seed{index:02d}"
    nickname = f"SeedUser{index:02d}"

    status, body = _request(
        "POST",
        "/api/auth/login",
        json={"username": username, "password": SEED_PASSWORD},
    )
    if status == 200 and body.get("code") == 0:
        data = body["data"]
        return SeedAccount(
            index=index,
            username=username,
            nickname=nickname,
            user_id=int(data["user"]["id"]),
            token=data["token"],
            created=False,
        )

    status, body = _request(
        "POST",
        "/api/auth/register",
        json={"username": username, "password": SEED_PASSWORD, "nickname": nickname},
    )
    if status == 200 and body.get("code") == 0:
        data = body["data"]
        return SeedAccount(
            index=index,
            username=username,
            nickname=nickname,
            user_id=int(data["user"]["id"]),
            token=data["token"],
            created=True,
        )

    if status == 409:
        status, body = _request(
            "POST",
            "/api/auth/login",
            json={"username": username, "password": SEED_PASSWORD},
        )
        if status == 200 and body.get("code") == 0:
            data = body["data"]
            return SeedAccount(
                index=index,
                username=username,
                nickname=nickname,
                user_id=int(data["user"]["id"]),
                token=data["token"],
                created=False,
            )

    raise RuntimeError(f"准备种子用户 {username} 失败: status={status}, body={body}")


def list_user_posts(user_id: int) -> Dict[str, int]:
    existing: Dict[str, int] = {}
    cursor: Optional[str] = None
    while True:
        params: Dict[str, Any] = {"limit": 50}
        if cursor:
            params["cursor"] = cursor
        status, body = _request("GET", f"/api/users/{user_id}/posts", params=params)
        if status != 200 or body.get("code") != 0:
            raise RuntimeError(f"查询用户 {user_id} 帖子失败: status={status}, body={body}")
        data = body.get("data") or {}
        for item in data.get("items") or []:
            existing[item["title"]] = int(item["id"])
        if not data.get("has_more") or not data.get("next_cursor"):
            break
        cursor = data["next_cursor"]
    return existing


def ensure_user_posts(user: SeedAccount) -> List[SeedPostItem]:
    existing_by_title = list_user_posts(user.user_id)
    result: List[SeedPostItem] = []

    for p_idx in range(1, SEED_POSTS_PER_USER + 1):
        title = f"SeedPost {user.username} #{p_idx:02d}"
        if title in existing_by_title:
            result.append(
                SeedPostItem(
                    post_id=existing_by_title[title],
                    author_id=user.user_id,
                    title=title,
                    created=False,
                )
            )
            continue

        tags = _TAG_POOL[(user.index + p_idx) % len(_TAG_POOL)]
        content = (
            f"这是由 {user.username} 发布的第 {p_idx} 篇压测与混沌实验种子帖子，"
            f"用于填充热门流、帖子详情与异步通知测试数据（标签：{tags}）。"
        )
        status, body = _request(
            "POST",
            "/api/posts",
            token=user.token,
            json={"title": title, "content": content, "cover_url": "", "tags": tags},
        )
        if status != 200 or body.get("code") != 0:
            raise RuntimeError(f"发帖失败 ({title}): status={status}, body={body}")
        result.append(
            SeedPostItem(
                post_id=int(body["data"]["id"]),
                author_id=user.user_id,
                title=title,
                created=True,
            )
        )
    return result


def list_following_ids(user_id: int) -> set:
    following = set()
    offset = 0
    while True:
        status, body = _request(
            "GET",
            f"/api/users/{user_id}/following",
            params={"limit": 50, "offset": offset},
        )
        if status != 200 or body.get("code") != 0:
            raise RuntimeError(f"查询关注列表失败 ({user_id}): status={status}, body={body}")
        data = body.get("data") or {}
        items = data.get("items") or []
        for item in items:
            following.add(int(item["id"]))
        if not data.get("has_more") or not items:
            break
        offset += len(items)
    return following


def ensure_follows_for_user(
    follower: SeedAccount, target_ids: List[int]
) -> Tuple[int, int]:
    existing = list_following_ids(follower.user_id)
    created_cnt = 0
    skipped_cnt = 0
    for target_id in target_ids:
        if target_id in existing:
            skipped_cnt += 1
            continue
        status, body = _request(
            "POST",
            f"/api/users/{target_id}/follow",
            token=follower.token,
        )
        if status != 200 or body.get("code") != 0:
            raise RuntimeError(
                f"关注失败 ({follower.user_id} -> {target_id}): status={status}, body={body}"
            )
        created_cnt += 1
    return created_cnt, skipped_cnt


def like_post(token: str, post_id: int) -> None:
    status, body = _request("POST", f"/api/posts/{post_id}/like", token=token)
    if status != 200 or body.get("code") != 0:
        raise RuntimeError(f"点赞失败 (post_id={post_id}): status={status}, body={body}")


def main() -> int:
    check_target_environment()

    with ThreadPoolExecutor(max_workers=SEED_WORKERS) as pool:
        users = list(pool.map(ensure_user, range(1, SEED_USERS + 1)))
    users.sort(key=lambda u: u.index)
    users_created = sum(1 for u in users if u.created)

    posts: List[SeedPostItem] = []
    with ThreadPoolExecutor(max_workers=SEED_WORKERS) as pool:
        for batch in pool.map(ensure_user_posts, users):
            posts.extend(batch)
    posts.sort(key=lambda p: (p.author_id, p.title))
    posts_created = sum(1 for p in posts if p.created)

    rng = random.Random(RANDOM_SEED)

    follow_tasks: List[Tuple[SeedAccount, List[int]]] = []
    for user in users:
        candidates = [u.user_id for u in users if u.user_id != user.user_id]
        targets = rng.sample(candidates, min(SEED_FOLLOWS_PER_USER, len(candidates)))
        follow_tasks.append((user, targets))

    follows_created = 0
    follows_skipped = 0
    with ThreadPoolExecutor(max_workers=SEED_WORKERS) as pool:
        futures = [
            pool.submit(ensure_follows_for_user, follower, targets)
            for follower, targets in follow_tasks
        ]
        for fut in as_completed(futures):
            c_cnt, s_cnt = fut.result()
            follows_created += c_cnt
            follows_skipped += s_cnt

    like_tasks: List[Tuple[str, int]] = []
    for post in posts:
        candidates = [u for u in users if u.user_id != post.author_id]
        like_n = rng.randint(1, min(5, len(candidates)))
        for liker in rng.sample(candidates, like_n):
            like_tasks.append((liker.token, post.post_id))

    with ThreadPoolExecutor(max_workers=SEED_WORKERS) as pool:
        futures = [pool.submit(like_post, token, post_id) for token, post_id in like_tasks]
        for fut in as_completed(futures):
            fut.result()

    status, hot_body = _request("GET", "/api/feed/hot", params={"limit": 20})
    if status != 200 or hot_body.get("code") != 0:
        raise RuntimeError(f"验证热门流失败: status={status}, body={hot_body}")
    hot_items = (hot_body.get("data") or {}).get("items") or []

    print(
        f"seed done: users={len(users)} (created={users_created}), "
        f"posts={len(posts)} (created={posts_created}), "
        f"follows_created={follows_created} (skipped={follows_skipped}), "
        f"likes_synced={len(like_tasks)}, hot_feed_page1={len(hot_items)}"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
