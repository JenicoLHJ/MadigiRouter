# 恢复 otad 服务

otad 若下线（域名落到托管商默认页/404），按 `docs/OTA-GITHUB-TRANSITION.md` 的前置条件恢复：

1. 确认托管账户未暂停、域名绑定到正确文档根。
2. 上传 otad 二进制到 `<部署目录>/otad`（`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o otad ./cmd/otad`，或复用构建产物）。
3. 写 `<部署目录>/otad.env`（**每行用 `export` 前缀**，`start-otad.sh` 通过 `nohup env` 继承环境）：`MAR_OTA_APP_ID`、`MAR_OTA_API_KEY`、`MAR_OTA_ADMIN_KEY`、`MAR_OTA_SITE_URL`、`MAR_OTA_PUBLIC_URL`。
4. 把 `deploy/superwork-proxy.php` 放到 `<文档根>/MRA/ota/index.php`；Apache 若取不到 PATH_INFO，加 `.htaccess`：`AcceptPathInfo On`。
5. 运行 `deploy/start-otad.sh` 并加 cron（`@reboot` + 每 2 分钟）。
6. 验证：`curl https://ota.example.com/MRA/ota/index.php/healthz` 返回 `{"ok":true,...}`，再用 `cmd/mar-ota catalog` 带 app key 走完整链路读一次目录。

otad 只监听 `127.0.0.1:18090`，公网只暴露 PHP 代理。
