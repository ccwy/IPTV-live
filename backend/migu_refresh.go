package main

// 咪咕 token 月度刷新（参考 akiralereal/iptv utils/refreshToken.js + EncryUtils.js）：
// AES-256-CBC 加密请求体 + RSA 私钥 PKCS1 签名，服务端续期、响应不回新 token。
// akiralereal 实测教训：刷新频率必须真一个月一次（疑似封号原因），首次只计时不刷。
// 本实现进程内计时：启动后 30 天首次刷新，此后每 30 天；不写文件，重启重新计时。

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const miguRefreshURL = "https://migu-app-umnb.miguvideo.com/login/token_refresh_migu_plus"

// 社区公开实现内嵌的 AES key/IV 与 RSA 私钥（akiralereal EncryUtils.js）
const miguAESKey = "MQDUjI19MGe3BhaqTlpc9g=="
const miguAESIV = "abcdefghijklmnop"
const miguRSAKeyB64 = "MIICdQIBADANBgkqhkiG9w0BAQEFAASCAl8wggJbAgEAAoGBAOhvWsrglBpQGpjB8okxLUCaaiKKOytn9EtvytB5tKDchmgkSaXpreWcDy/9imsuOiVCSdBr6hHjrTN7QKkA4/QYS8ptiFv1ap61PiAyRFDI1b8wp2haJ6HF1rDShG2XdfWIhLk4Hj6efVZA" +
	"Sfa3taM7C8NseWoWh05Cp26g4hXZAgMBAAECgYBzqZXghsisH1hc04ZBRrth/nT6Ixc2jlA+ia6+9xEvSw2HHSeY7COgsnvMQbpzg1lj2QyqLkkYBdfWWmrerpa/mb7jm6w95YKs5Ndii8NhFWvC0eGK8Ygt02DeLohmkQu3B+Yq8JszjB7tQJRR2kdG6cPt" +
	"Kp99ZTyyPom/9uD+AQJBAPxCwajHAkCuH4+aKdZhH6n7oDAxZoMH/mihDRxHZJofnT+K662QCCIx0kVCl64s/wZ4YMYbP8/PWDvLMNNWC7ECQQDr4V23KRT9fAPAN8vBq2NqjLAmEx+tVnd4maJ16Xjy5Q4PSRiAXYLSr9uGtneSPP2fd/tja0IyawlP5UPL" +
	"r76pAkAeXqMWAK+CvfPKxBKZXqQDQOnuI2RmDgZQ7mK3rtirvXae+ciZ4qc4Bqt77yJ3s68YRlHQR+OMzzeeKz47kzZhAkAPteH1ChJw06q4Sb8TdiPX++jbkFiCxgiN" +
	"CsaMTfGVU/Y8xGSSYCgPelEHxu1t2wwVa/tdYs505zYmkSGT1NaJAkBCS5hymXsAB92Fx8eGW5WpLfnpvxl8nOcP+eNXobi8Sc6q1FmoHi8snbcmBhidcDdcieKn+DbXGG3BQE/OCOkM"

func miguAESEncrypt(plain string) (string, error) {
	key := make([]byte, 32)
	copy(key, miguAESKey)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	data := []byte(plain)
	pad := aes.BlockSize - len(data)%aes.BlockSize
	data = append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, []byte(miguAESIV)).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(out), nil
}

func miguRSASign(data string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(miguRSAKeyB64)
	if err != nil {
		return "", err
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return "", err
	}
	priv, ok := k.(*rsa.PrivateKey)
	if !ok {
		return "", fmt.Errorf("RSA key type %T", k)
	}
	// Node crypto.privateEncrypt(RSA_PKCS1_PADDING) = PKCS1v15 type1 原始签名（无 DigestInfo）
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.Hash(0), []byte(data))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

func miguRefreshToken() bool {
	if miguUserID == "" || miguToken == "" {
		return false
	}
	base := fmt.Sprintf(`{"userToken":%s,"autoDelay":true,"deviceId":"","userId":%s,"timestamp":"%d"}`,
		strconv.Quote(miguToken), strconv.Quote(miguUserID), time.Now().Unix())
	enc, err := miguAESEncrypt(base)
	if err != nil {
		return false
	}
	body := `{"data":"` + enc + `"}`
	sign, err := miguRSASign(miguMD5(body))
	if err != nil {
		return false
	}
	// akiralereal encodeURLEncoder：encodeURIComponent 后 %20->+
	signEnc := strings.ReplaceAll(url.QueryEscape(sign), "+", "%20")
	signEnc = strings.ReplaceAll(signEnc, "%20", "+")
	reqURL := miguRefreshURL + "?clientId=27fb3129-5a54-45bc-8af1-7dc8f1155501&sign=" + signEnc + "&signType=RSA"
	req, err := http.NewRequest(http.MethodPost, reqURL, strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("userId", miguUserID)
	req.Header.Set("userToken", miguToken)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := miguHTTPClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var out struct {
		ResultCode string `json:"resultCode"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = json.Unmarshal(b, &out)
	return out.ResultCode == "REFRESH_TOKEN_SUCCESS"
}

func init() {
	if miguUserID == "" || miguToken == "" || !envBool("MIGU_REFRESH_TOKEN", true) {
		return
	}
	go func() {
		t := time.NewTicker(30 * 24 * time.Hour)
		defer t.Stop()
		for range t.C {
			if miguRefreshToken() {
				logInfof("[MIGU] token 刷新成功")
			} else {
				logWarnf("[MIGU] token 刷新失败，下个周期再试")
			}
		}
	}()
}
