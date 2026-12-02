"""图片上传接口：正向读写闭环、未登录鉴权、非法格式与 4MB+1B 越界校验。"""

import pytest

from clients.upload import UploadClient

# 内存构造一张合法的 1x1 透明 PNG（67 字节，带完整 PNG 文件头 Magic Bytes，无需依赖外部图片文件）
MINIMAL_PNG = (
    b"\x89PNG\r\n\x1a\n"
    b"\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"
    b"\x00\x00\x00\nIDATx\x9cc\x00\x01\x00\x00\x05\x00\x01\r\n-\xb4"
    b"\x00\x00\x00\x00IEND\xaeB`\x82"
)
MAX_IMAGE_SIZE = 4 * 1024 * 1024  # 4MB


@pytest.mark.smoke
def test_upload_image_success_and_accessible(registered_user):
    """正向读写闭环：上传合法 PNG 成功，且返回的静态 URL 可正常读取原图字节。"""
    resp = registered_user.upload.upload_image("demo.png", MINIMAL_PNG)

    assert resp.ok, f"上传图片失败: {resp.status_code} {resp.message}"
    url = resp.data["url"]
    assert url.startswith("/uploads/")
    assert url.endswith(".png")

    # 读写闭环：直接 GET 静态资源地址，确认落盘成功且内容与上传字节完全一致
    fetched = registered_user.http.session.get(
        f"{registered_user.http.base_url}{url}",
        timeout=10,
    )
    assert fetched.status_code == 200
    assert fetched.content == MINIMAL_PNG


def test_upload_image_without_auth_unauthorized(anonymous_client):
    """未登录上传应返回 401（组合模式直接传入无 Token 的 anonymous_client）。"""
    resp = UploadClient(anonymous_client).upload_image("demo.png", MINIMAL_PNG)

    assert resp.status_code == 401
    assert resp.code == 401


def test_upload_image_unsupported_extension_bad_request(registered_user):
    """非图片后缀（.txt）应被拦截返回 400。"""
    resp = registered_user.upload.upload_image("note.txt", b"plain text", "text/plain")

    assert resp.status_code == 400
    assert resp.code == 400
    assert "unsupported" in resp.message.lower()


def test_upload_image_exceeds_max_size_bad_request(registered_user):
    """贴边越界：上传 4MB + 1 字节的 PNG 应被拦截返回 400。"""
    oversized = b"\x00" * (MAX_IMAGE_SIZE + 1)
    resp = registered_user.upload.upload_image("big.png", oversized)

    assert resp.status_code == 400
    assert resp.code == 400
