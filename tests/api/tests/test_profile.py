"""个人资料接口：查询契约、PATCH 局部更新、只读字段防篡改与昵称边界校验。"""

import pytest


@pytest.mark.smoke
def test_me_returns_profile_without_sensitive_fields(registered_user):
    """查询本人资料：锚定拿到真实对象，且严禁泄露敏感/内部字段。"""
    resp = registered_user.auth.me()

    assert resp.ok, f"查询个人资料失败: {resp.status_code} {resp.message}"
    assert resp.data["id"] == registered_user.user_id
    assert resp.data["username"] == registered_user.username
    assert "password_hash" not in resp.data
    assert "deleted_at" not in resp.data


def test_update_me_partial_update_preserves_other_fields(registered_user):
    """PATCH 局部更新：验证 trim 去空格，且只改 nickname 时不误清空 bio/avatar_url。"""
    first = registered_user.auth.update_me(
        nickname="  高测开  ",
        bio="专注接口与自动化测试",
        avatar_url="/uploads/demo.png",
    )
    assert first.ok, f"全量更新失败: {first.status_code} {first.message}"
    assert first.data["nickname"] == "高测开"

    second = registered_user.auth.update_me(nickname="局部更新A")
    assert second.ok, f"局部更新失败: {second.status_code} {second.message}"
    assert second.data["nickname"] == "局部更新A"
    assert second.data["bio"] == "专注接口与自动化测试"
    assert second.data["avatar_url"] == "/uploads/demo.png"


def test_update_me_ignores_readonly_fields(registered_user):
    """安全防篡改：请求体夹带 id/username/status 时，系统只读字段绝不被修改。"""
    resp = registered_user.auth.update_me(
        id=999,
        username="hacked",
        status=0,
        nickname="防篡改验证",
    )

    assert resp.ok, f"更新资料失败: {resp.status_code} {resp.message}"
    assert resp.data["nickname"] == "防篡改验证"
    assert resp.data["id"] == registered_user.user_id
    assert resp.data["username"] == registered_user.username
    assert resp.data["status"] == 1


@pytest.mark.parametrize(
    "bad_nickname",
    [
        "ab",                       # 边界：2 字符（低于下限 3）
        "一二三四五六七八九十甲乙丙",  # 边界：13 个中文汉字（超上限 12）
        "",                         # 无效等价类：空字符串
        "   ",                      # 无效等价类：纯空格（trim 后为空）
    ],
)
def test_update_me_invalid_nickname_bad_request(registered_user, bad_nickname):
    """参数化验证昵称非法边界与空值均返回 400。"""
    resp = registered_user.auth.update_me(nickname=bad_nickname)

    assert resp.status_code == 400
    assert resp.code == 400