"""测试配置：所有可变项集中在这里，便于切换环境。"""

import os
import re
from urllib.parse import urlparse


BASE_URL = (
    os.environ.get("BASE_URL")
    or os.environ.get("DEVFLOW_BASE_URL")
    or "http://127.0.0.1:8080"
)

REQUEST_TIMEOUT = float(os.environ.get("DEVFLOW_TIMEOUT", "10"))

ALLOW_REMOTE_TESTS = os.environ.get("DEVFLOW_ALLOW_REMOTE_TESTS", "").lower() == "true"

DEFAULT_PASSWORD = "devflow123"

NOTIFICATION_POLL_TIMEOUT = float(os.environ.get("DEVFLOW_NOTIFY_TIMEOUT", "5"))
NOTIFICATION_POLL_INTERVAL = 0.3

_GO_DSN_RE = re.compile(
    r"^(?P<user>[^:@]+):(?P<password>[^@]*)@tcp\((?P<host>[^:]+):(?P<port>\d+)\)/(?P<db>[^?]+)"
)


def get_mysql_config() -> dict:
    """解析 MySQL 连接配置，优先读取 MYSQL_DSN，其次读取 DEVFLOW_MYSQL_*。"""
    dsn = os.environ.get("MYSQL_DSN", "").strip()
    if dsn:
        if dsn.startswith("mysql://"):
            parsed = urlparse(dsn)
            return {
                "host": parsed.hostname or "127.0.0.1",
                "port": int(parsed.port or 3307),
                "user": parsed.username or "devflow",
                "password": parsed.password or "devflow",
                "database": parsed.path.lstrip("/") or "devflow",
            }
        match = _GO_DSN_RE.match(dsn)
        if match:
            return {
                "host": match.group("host"),
                "port": int(match.group("port")),
                "user": match.group("user"),
                "password": match.group("password"),
                "database": match.group("db"),
            }
        raise ValueError(f"无法解析 MYSQL_DSN 格式: {dsn}")

    return {
        "host": os.environ.get("DEVFLOW_MYSQL_HOST", "127.0.0.1"),
        "port": int(os.environ.get("DEVFLOW_MYSQL_PORT", "3307")),
        "user": os.environ.get("DEVFLOW_MYSQL_USER", "devflow"),
        "password": os.environ.get("DEVFLOW_MYSQL_PASSWORD", "devflow"),
        "database": os.environ.get("DEVFLOW_MYSQL_DB", "devflow"),
    }
