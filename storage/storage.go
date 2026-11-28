package storage

import (
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/qingpai/goutil/log"
	"github.com/qingpai/goutil/util"
	"mime/multipart"
	"net/url"
	"strings"
	"time"
)

var (
	//代理前缀，会在生成的url前加上这个前缀
	_proxyPrefix string
	//存储类型，支持 aliyunoss、minio 和 qpfs
	_storageType string

	_endpoint        string
	_accessKeyID     string
	_secretAccessKey string
	_bucketName      string
	//url prefix
	_prefix string
)

func Init(proxyPrefix string, storageType string, endpoint string, accessKeyID string, secretAccessKey string, bucketName string, prefix string) {
	_proxyPrefix = proxyPrefix
	_storageType = storageType
	_endpoint = endpoint
	_accessKeyID = accessKeyID
	_secretAccessKey = secretAccessKey
	_bucketName = bucketName
	_prefix = prefix
}

type Provider interface {
	PutObject(key string, fileHeader *multipart.FileHeader) (*UploadInfo, error)
	GetObject(key string) ([]byte, error)
	SignUrl(key string, duration time.Duration) (*url.URL, error)
	RemoveObject(key string) error
}

type UploadInfo struct {
	Bucket   string `json:"bucket"`
	Key      string `json:"key"`
	FileName string `json:"fileName"`
}

// PutObject 上传文件
func PutObject(key string, fileHeader *multipart.FileHeader) (gin.H, error) {
	provider, err := NewProvider(_storageType, _endpoint, _accessKeyID, _secretAccessKey, _bucketName)
	if err != nil {
		return nil, err
	}
	if _prefix != "" {
		key = fmt.Sprintf("%s/%s", _prefix, key)
	}

	uploadInfo, err := provider.PutObject(key, fileHeader)

	if err != nil {
		log.Errorf("上传失败: er = %v", err)
		log.Errorf("上传失败: uploadInfo = %s", util.ToString(uploadInfo))
		return nil, err
	}

	duration := time.Duration(1) * time.Hour
	signedUrl, err := PresignedGet(key, duration)
	if err != nil {
		return nil, err
	}

	result := gin.H{
		"key":      key,
		"name":     fileHeader.Filename,
		"size":     fileHeader.Size,
		"url":      signedUrl,
		"expireAt": time.Now().Add(duration),
	}

	return result, nil
}

// PresignedGet 获取签名后的文件url
func PresignedGet(key string, duration time.Duration) (string, error) {
	provider, err := NewProvider(_storageType, _endpoint, _accessKeyID, _secretAccessKey, _bucketName)
	if err != nil {
		return "", err
	}

	urlResp, err := provider.SignUrl(key, duration)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%s%s?%s", _proxyPrefix, urlResp.EscapedPath(), urlResp.RawQuery), nil
}

// BatchPresignedGet 批量获取签名后的文件url
func BatchPresignedGet(key string, duration time.Duration) (map[string]gin.H, error) {
	provider, err := NewProvider(_storageType, _endpoint, _accessKeyID, _secretAccessKey, _bucketName)
	if err != nil {
		return nil, err
	}

	keyList := strings.Split(key, ",")

	urls := make(map[string]gin.H)
	for _, key := range keyList {
		if key == "" {
			continue
		}
		signedUrl, err := provider.SignUrl(key, duration)
		if err != nil {
			return nil, err
		}

		urlString := fmt.Sprintf("%s%s?%s", _proxyPrefix, signedUrl.EscapedPath(), signedUrl.RawQuery)
		urls[key] = gin.H{"url": urlString, "expireAt": time.Now().Add(duration)}
	}

	return urls, nil
}

// NewProvider selects a backend without changing callers' business object keys.
// For qpfs, accessKeyID is appId and secretAccessKey is appSecret.
func NewProvider(storageType, endpoint, accessKeyID, secretAccessKey, bucketName string) (Provider, error) {
	switch storageType {
	case "aliyunoss":
		return NewAliyunOss(endpoint, accessKeyID, secretAccessKey, bucketName), nil
	case "minio":
		return NewMinio(endpoint, accessKeyID, secretAccessKey, bucketName), nil
	case "qpfs":
		return NewQpfs(endpoint, accessKeyID, secretAccessKey, bucketName), nil
	default:
		return nil, errors.New("invalid storage type")
	}
}
