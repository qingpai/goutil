# Storage providers

`Provider` 保持 `PutObject`、`GetObject`、`SignUrl`、`RemoveObject` 四个方法，支持 `minio`、`aliyunoss` 和 `qpfs`。调用方统一通过 `NewProvider(type, endpoint, accessKeyID, secretAccessKey, bucketName)` 获取实现，未知类型返回错误。

QPFS 用法：

```go
provider, err := storage.NewProvider("qpfs", "http://qpfs:8535", appID, appSecret, "erpcdc")
if err != nil { return err }
// key 始终是 bucket 内的原业务 key；不要自行添加 erpcdc/。
signed, err := provider.SignUrl("13/optometry/2025/06/22/example.jpg", 24*time.Hour)
```

- `endpoint` 是含 HTTP(S) 协议的 QPFS 地址，不含凭证、查询参数或 fragment。推荐使用服务内网根地址。
- `accessKeyID` 映射到 QPFS appId，`secretAccessKey` 映射到 appSecret，密钥只保存在业务后端。
- 上传调用 `POST /v1/upload?bucket=...&objectKey=...`，字段为 `upfile`。要求 QPFS 支持 objectKey；若返回 key 不一致会报错，不会默默把随机 key 当原 key 使用。
- 所有对外业务 key 与 `UploadInfo.Key` 保持不含 bucket。适配器为 QPFS 请求添加一次 bucket 前缀；业务 key 本身即使以 bucket 同名目录开头，也不会被错误裁剪。
- `SignUrl` 向 QPFS 请求签名，返回 `/v1/get?key=...&token=...`。调用方不要使用 QPFS 响应中 `url` 字段作为接口地址。
- `GetObject` 先申请短期下载 token，再下载字节；下载请求不携带 API JWT。
- `RemoveObject` 删除相同 bucket/key。QPFS 文件不存在时返回错误，不会伪装成删除成功。
- `Init`、`PutObject`、`PresignedGet`、`BatchPresignedGet` 的原签名不变，增加 type=qpfs 即可。公开代理 URL 仍由 proxyPrefix 与 provider 路径/查询组成。
- API JWT 使用 HS256、iss=appId、sub=qpfs-api、aud=qpfs，时长 60 秒；服务端 auth.expire 至少 60 秒。下载时长按秒传递，不传纳秒。
- HTTP 超时为 5 分钟，默认不跟随重定向；`Qpfs.HTTPClient` 可用于自定义传输与测试。错误不暴露下载签名 URL 或服务端响应正文。

QPFS 仍执行其文件大小、扩展名和内容策略；只有允许的图片能 inline 预览。复用旧 MinIO 普通文件目录时，在 QPFS 应用中设置 storageDir 为 bucket 的父目录，停止 MinIO 写入，保留旧 key，无需复制文件。不能直接复用 xl.meta/纠删码/压缩/加密对象。
