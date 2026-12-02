"""图片上传接口封装。"""

from clients.base import ApiResponse, BaseClient


class UploadClient:
    def __init__(self, http: BaseClient):
        self.http = http

    def upload_image(
        self,
        filename: str,
        content: bytes,
        content_type: str = "image/png",
    ) -> ApiResponse:
        return self.http.post(
            "/api/uploads/image",
            files={"file": (filename, content, content_type)},
        )
