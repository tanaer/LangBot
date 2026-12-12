# 微信定制版

若 GHCR 推送失败，从对应 Actions 运行页面下载备用镜像包（保留 3 天）。解压外层 ZIP 后执行 `docker load -i langbot-wechat.tar.gz`。

基线为官方 v4.12.2。保留 master 同步上游。推送到 custom-wechat 后，Actions 测试桥接并发布 ghcr.io/tanaer/langbot-wechat:<完整提交 SHA>。首次使用需在 fork 启用 Actions。构建不自动切换生产。

镜像只替换 WeChatPad 适配器。升级时合并官方稳定标签，更新 custom/Dockerfile 的基础镜像摘要，核对该版本未修改的适配器 SHA256，复查图片异常和事件转换处理。若上游已修复则去掉对应修改。切换前备份完整数据，将 Compose 两个服务指向验证后的镜像摘要，同时去掉原适配器挂载。回滚时恢复原 Compose 和配套数据。

bridge 是独立服务。在目录内运行 go test ./... 和 CGO_ENABLED=0 go build .。部署时沿用服务器环境变量和事件配置，禁止提交密钥和线上日志。

plugins.patch 包含 waifu_bot 和 AIImagePlugin 的差异。仅对匹配的原始插件版本操作。在临时副本的 plugin-runtime/artifacts/sha256 目录执行 git apply --check <补丁绝对路径>，通过后执行 git apply <补丁绝对路径>。已修改版本用 git apply --reverse --check 验证。插件换版后先对照新源码重新生成差异。手动部署前备份并停止插件运行时，保留插件配置。
