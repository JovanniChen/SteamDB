// login.go - Steam登录相关功能实现
// 包含用户认证、RSA加密、令牌管理等核心登录逻辑
package Dao

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JovanniChen/SteamDB/Steam/Constants"
	"github.com/JovanniChen/SteamDB/Steam/Errors"
	"github.com/JovanniChen/SteamDB/Steam/Logger"
	"github.com/JovanniChen/SteamDB/Steam/Model"
	"github.com/JovanniChen/SteamDB/Steam/Param"
	"github.com/JovanniChen/SteamDB/Steam/Protoc"
	"github.com/JovanniChen/SteamDB/Steam/Utils"
	"google.golang.org/protobuf/proto"
)

// min 返回两个整数中的较小值
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// protoUnmarshalWithRetry 带重试的protobuf解析函数
// 在proto解析失败时提供重试机制和详细的调试信息
func protoUnmarshalWithRetry(data []byte, pb proto.Message, funcName string, maxRetries int) error {
	if len(data) == 0 {
		return Errors.Error(funcName + ": 服务器返回空响应")
	}

	var lastErr error
	for i := 0; i < maxRetries; i++ {
		err := proto.Unmarshal(data, pb)
		if err == nil {
			return nil
		}
		lastErr = err

		// 记录调试信息
		Logger.Warnf("%s proto解析失败 (尝试 %d/%d) - 数据长度: %d, 前32字节: %x, 错误: %v",
			funcName, i+1, maxRetries, len(data), data[:min(32, len(data))], err)

		if i < maxRetries-1 {
			// 短暂等待后重试
			Logger.Infof("%s 将在1秒后重试...", funcName)
			// 这里可以加入time.Sleep(time.Second)，但需要导入time包
		}
	}

	return Errors.Error(funcName + ": proto解析失败，已重试" + fmt.Sprintf("%d", maxRetries) + "次 - " + lastErr.Error())
}

// LoginCookie Steam登录Cookie结构体
// 存储登录成功后的会话信息
type LoginCookie struct {
	SteamLoginSecure string `json:"steamLoginSecure"` // Steam安全登录令牌
	SessionId        string `json:"sessionid"`        // 会话ID
	//SteamLanguage    string `json:"Steam_Language"`    // Steam语言设置（已注释）
}

// Credentials 用户凭据结构体
// 存储用户的登录信息和认证状态
type Credentials struct {
	Password     string                  // 用户密码
	Username     string                  // 用户名
	Nickname     string                  // 用户昵称
	SteamID      uint64                  // Steam用户ID
	RSATimeStamp string                  // RSA时间戳，用于密码加密
	AccessToken  string                  // 访问令牌
	RefreshToken string                  // 刷新令牌
	Language     string                  // 语言偏好设置
	CountryCode  string                  // 国家代码
	SteamOffset  int64                   // Steam服务器时间偏差
	LoginCookies map[string]*LoginCookie // 各域名的登录Cookie映射
}

// AccessToken 获取访问令牌
// 返回当前有效的访问令牌，用于API调用认证
// 返回值：访问令牌字符串和可能的错误
func (d *Dao) AccessToken() (string, error) {
	if d.credentials.AccessToken == "" {
		return "", Errors.Error("未获取到")
	}
	return d.credentials.AccessToken, nil
}

func (d *Dao) SteamOffset() int64 {
	return d.credentials.SteamOffset
}

// GetUsername 获取当前用户的用户名
// 返回值：Username
func (d *Dao) GetUsername() string {
	return d.credentials.Username
}

func (d *Dao) GetSteamOffset() int64 {
	return d.credentials.SteamOffset
}

// GetSteamID 获取当前用户的Steam ID
// 返回值：Steam ID
func (d *Dao) GetSteamID() uint64 {
	return d.credentials.SteamID
}

// GetNickname 获取用户昵称
// 返回值：昵称字符串
func (d *Dao) GetNickname() string {
	return d.credentials.Nickname
}

// GetRefreshToken 获取刷新令牌
// 返回值：刷新令牌字符串
func (d *Dao) GetRefreshToken() string {
	return d.credentials.RefreshToken
}

// GetCountryCode 获取用户国家代码
// 返回值：国家代码字符串
func (d *Dao) GetCountryCode() string {
	return d.credentials.CountryCode
}

func (d *Dao) GetLanguage() string {
	return d.credentials.Language
}

// GetBalance 获取用户余额
// 返回值：余额
func (d *Dao) GetBalance() int {
	userInfo, err := d.getUserInfo()
	if err != nil {
		return 0
	}
	Logger.Infof("userInfo -> %v", userInfo)
	return userInfo.Balance
}

// GetWaitBalance 获取待处理余额
// 返回值：待处理余额
func (d *Dao) GetWaitBalance() int {
	userInfo, err := d.getUserInfo()
	if err != nil {
		return 0
	}
	return userInfo.WaitBalance
}

func (d *Dao) GetBalanceAndWaitBalance() (int, int) {
	userInfo, err := d.getUserInfo()
	if err != nil {
		return 0, 0
	}
	return userInfo.Balance, userInfo.WaitBalance
}

func (d *Dao) GetUserInfo() (*UserInfo, error) {
	return d.getUserInfo()
}

// GetLoginCookies 获取登录Cookie信息
// 返回值：登录Cookie映射
func (d *Dao) GetLoginCookies() map[string]*LoginCookie {
	return d.credentials.LoginCookies
}

// getRSA 获取Steam RSA公钥用于密码加密
// Steam使用RSA加密来保护用户密码在传输过程中的安全性
// 参数：username - 要登录的用户名
// 返回值：Steam公钥信息和可能的错误
func (d *Dao) getRSA(username string) (*Model.SteamPublicKey, error) {
	// 构建获取公钥的请求参数
	publicKeySend := &Protoc.GetPasswordRSAPublicKeySend{
		AccountName: username,
	}

	// 将请求参数序列化为protobuf格式
	data, err := proto.Marshal(publicKeySend)
	if err != nil {
		return nil, err
	}

	// 构建URL参数
	params := Param.Params{}
	params.SetString("origin", Constants.CommunityOrigin)
	params.SetString("input_protobuf_encoded", base64.StdEncoding.EncodeToString(data))

	// 创建HTTP请求
	req, err := d.NewRequest("GET", Constants.GetPasswordRSAPublicKey+"?"+params.ToUrl(), nil)
	if err != nil {
		return nil, err
	}

	// 设置必要的请求头
	req.Header.Add("origin", Constants.CommunityOrigin)
	req.Header.Set("referer", Constants.CommunityOrigin+"/")

	// 发送请求并重试
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// 检查响应状态码
	if resp.StatusCode != 200 {
		return nil, Errors.ResponseError(resp.StatusCode)
	}

	// 读取响应体
	buf := new(bytes.Buffer)
	if _, err = buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}

	// 解析响应数据为protobuf格式
	keySendReceive := &Protoc.GetPasswordRSAPublicKeySendReceive{}

	// 使用重试机制解析protobuf
	if err = protoUnmarshalWithRetry(buf.Bytes(), keySendReceive, "getRSA", 3); err != nil {
		return nil, err
	}

	// 构建Steam公钥对象并返回
	spk := new(Model.SteamPublicKey)
	spk.Success = true                             // 标记获取成功
	spk.Timestamp = keySendReceive.Timestamp       // RSA时间戳
	spk.PublicKeyMod = keySendReceive.PublickeyMod // 公钥模数
	spk.PublicKeyExp = keySendReceive.PublickeyExp // 公钥指数
	return spk, nil
}

// 轮询认证会话的超时与间隔控制参数
const (
	pollTimeout       = 60 * time.Second // 整体轮询超时时间
	pollMinInterval   = 1 * time.Second  // 单次轮询的最小间隔
	pollMaxInterval   = 5 * time.Second  // 单次轮询的最大间隔（退避上限）
	pollDefaultPeriod = 1 * time.Second  // 服务端未下发 interval 时使用的默认间隔
)

// pollAuthSessionStatus 轮询身份验证会话状态
// 提交验证码后，Steam 侧需要一段时间结算，因此必须反复轮询直到拿到令牌或超时。
// 参数：
//
//	clientId - 客户端ID
//	requestId - 请求ID字节数组
//	interval - 服务端建议的轮询间隔（秒），<= 0 时使用默认值
//
// 返回值：认证状态响应和可能的错误
func (d *Dao) pollAuthSessionStatus(clientId uint64, requestId []byte, interval float32) (*Protoc.PollAuthSessionStatusReceive, error) {
	// 计算轮询间隔，服务端下发值优先，并限制在合理区间内
	period := pollDefaultPeriod
	if interval > 0 {
		period = time.Duration(float64(interval) * float64(time.Second))
	}
	if period < pollMinInterval {
		period = pollMinInterval
	}
	if period > pollMaxInterval {
		period = pollMaxInterval
	}

	deadline := time.Now().Add(pollTimeout)
	var lastResult int
	attempt := 0

	for {
		attempt++

		credentialsReceive, result, err := d.pollAuthSessionStatusOnce(clientId, requestId)
		if err != nil {
			return nil, err
		}
		if credentialsReceive != nil {
			Logger.Infof("pollAuthSessionStatus 第 %d 次轮询成功", attempt)
			return credentialsReceive, nil
		}
		lastResult = result

		// 尚未就绪时记录一次，便于观察首次登录（新设备）的等待行为
		Logger.Infof("pollAuthSessionStatus 第 %d 次未就绪 (x_eresult=%d)，%s 后重试", attempt, result, period)

		if !time.Now().Add(period).Before(deadline) {
			return nil, Errors.Error(fmt.Sprintf(
				"pollAuthSessionStatus: 轮询超时(%s)，共尝试 %d 次，最后一次 x_eresult=%d",
				pollTimeout, attempt, lastResult))
		}

		time.Sleep(period)
	}
}

// pollAuthSessionStatusOnce 执行单次轮询
// 返回 (令牌, 0, nil) 表示成功；返回 (nil, x_eresult, nil) 表示服务端尚未就绪，可继续轮询。
func (d *Dao) pollAuthSessionStatusOnce(clientId uint64, requestId []byte) (*Protoc.PollAuthSessionStatusReceive, int, error) {
	// 构建轮询请求数据
	loginData := &Protoc.PollAuthSessionStatusSend{
		ClientId:  clientId,
		RequestId: requestId,
	}

	// 序列化请求数据
	data, err := proto.Marshal(loginData)
	if err != nil {
		return nil, 0, err
	}

	// 构建POST请求参数
	params := Param.Params{}
	params.SetString("input_protobuf_encoded", base64.StdEncoding.EncodeToString(data))

	// 创建HTTP POST请求
	req, err := d.NewRequest("POST", Constants.PollAuthSessionStatus, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, 0, err
	}

	// 发送请求并获取响应
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// 检查响应状态码
	if resp.StatusCode != 200 {
		return nil, 0, Errors.ResponseError(resp.StatusCode)
	}

	// 获取Steam的响应结果代码
	eresult := resp.Header.Get("x-eresult")
	result, _ := strconv.Atoi(eresult)

	switch result {
	case 1: // 成功状态
		credentialsReceive := &Protoc.PollAuthSessionStatusReceive{}
		buf := new(bytes.Buffer)
		if _, err = buf.ReadFrom(resp.Body); err != nil {
			return nil, 0, err
		}

		if err = protoUnmarshalWithRetry(buf.Bytes(), credentialsReceive, "pollAuthSessionStatus", 3); err != nil {
			return nil, 0, err
		}
		return credentialsReceive, result, nil
	case 0, 2, 27: // 尚未完成：无结果 / 失败待重试 / 仍在等待用户确认
		return nil, result, nil
	default:
		// 其余结果码表示确定性失败，继续轮询没有意义
		return nil, result, Errors.Error("pollAuthSessionStatus: 登录被拒绝，x_eresult=" + eresult)
	}
}


// ajaxRefresh 刷新 仅用来获取steam ak_bmsc
func (d *Dao) ajaxRefresh() (*Model.RefreshResponse, error) {
	params := Param.Params{}
	params.SetString("redir", Constants.Origin+"/")
	req, err := d.NewRequest("POST", Constants.AjaxRefresh, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, Errors.ResponseError(resp.StatusCode)
	}

	m := map[string]string{}
	cookieArr := resp.Header["Set-Cookie"]
	for _, cookie := range cookieArr {
		cookies := strings.Split(cookie, ";")
		for _, item := range cookies {
			kv := strings.Split(item, "=")
			if len(kv) != 2 {
				continue
			}
			m[kv[0]] = kv[1]
		}
	}

	response := &Model.RefreshResponse{
		Cookie: m,
	}
	response.Success = true
	return response, nil
}

// finalizeLogin 登录最终阶段，返回steam登录各个域名所需要的信息
func (d *Dao) finalizeLogin(ak_bmsc, refreshToken, sessionid string) (*Model.FinalizeResponse, error) {
	params := Param.Params{}
	params.SetString("redir", "https://store.steampowered.com/login/?redir=&redir_ssl=1&snr=1_4_600__global-header")
	params.SetString("nonce", refreshToken)
	params.SetString("sessionid", sessionid)
	req, err := d.NewRequest("POST", Constants.FinalizeLogin, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Add("cookie", ak_bmsc)
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, Errors.ResponseError(resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	if _, err = buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	body := &Model.FinalizeResponse{}
	body.Success = true
	err = json.Unmarshal(buf.Bytes(), body)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// AutoLogin 登录具体域名
func (d *Dao) AutoLogin(url, nonce, auth string, steamID uint64, reDir string) (*Model.CheckLoginResponse, error) {
	params := Param.Params{}
	params.SetString("nonce", nonce)
	params.SetString("auth", auth)
	params.SetString("steamID", strconv.FormatUint(steamID, 10))
	params.SetString("redir", reDir)
	req, err := d.NewRequest("POST", url, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("cookie", "")
	req.Header.Set("origin", Constants.Origin)
	req.Header.Set("referer", Constants.Origin+"/")
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, Errors.ResponseError(resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	if _, err = buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	body := &struct {
		Result   int `json:"result"`
		RtExpiry int `json:"rtExpiry"`
	}{}
	err = json.Unmarshal(buf.Bytes(), body)
	if err != nil {
		return nil, err
	}
	switch body.Result {
	case 1:
		cookieArr := resp.Header["Set-Cookie"]
		steamLoginSecure := ""
		sessionid := ""
		for _, cookie := range cookieArr {
			cookies := strings.Split(cookie, ";")
			for _, item := range cookies {
				kv := strings.Split(item, "=")
				if len(kv) != 2 {
					continue
				}
				key := kv[0]
				value := kv[1]
				if key == "steamLoginSecure" {
					steamLoginSecure = value
				}
				if key == "sessionid" {
					sessionid = value
				}
			}
		}
		if steamLoginSecure == "" {
			Logger.Warn("steamLoginSecure is empty")
		}
		if sessionid == "" {
			sessionid = Utils.SafeHexString(12)
		}

		response := &Model.CheckLoginResponse{
			Url: url,
			Data: struct {
				SteamLoginSecure string `json:"steamLoginSecure"`
				SessionId        string `json:"sessionid"`
			}{SteamLoginSecure: steamLoginSecure, SessionId: sessionid},
		}
		response.Success = true
		response.Message = "成功加载"
		return response, nil
	}
	return nil, nil
}

// afterVerificationLogin 最后一步校验登录
func (d *Dao) afterVerificationLogin(clientId, steamId uint64, requestId []byte, interval float32) error {
	sessionStatusReceive, err := d.pollAuthSessionStatus(clientId, requestId, interval)
	if err != nil {
		return err
	}
	accessToken := sessionStatusReceive.AccessToken
	refreshToken := sessionStatusReceive.RefreshToken
	refresh, err := d.ajaxRefresh()
	if err != nil {
		return err
	}
	sessionid := Utils.SafeHexString(12)
	akBmsc := refresh.Cookie["ak_bmsc"]
	finalze, err := d.finalizeLogin(akBmsc, refreshToken, sessionid)
	if err != nil {
		return err
	}
	if !finalze.Success {
		return Errors.Unavailable()
	}
	wait := sync.WaitGroup{}
	wait.Add(len(finalze.TransferInfo))
	cookieList := make([]*Model.CheckLoginResponse, 0)
	for _, info := range finalze.TransferInfo {
		go func() {
			response, err := d.AutoLogin(info.Url, info.Params.Nonce, info.Params.Auth, steamId, "")
			if err == nil {
				if response.Success {
					cookieList = append(cookieList, response)
				}
			}
			wait.Done()
		}()
	}
	wait.Wait()
	d.credentials.SteamID = steamId
	d.credentials.AccessToken = accessToken
	d.credentials.RefreshToken = refreshToken
	d.credentials.LoginCookies = map[string]*LoginCookie{}
	for _, cookie := range cookieList {
		ur, _ := url.Parse(cookie.Url)

		d.credentials.LoginCookies[ur.Host] = &LoginCookie{
			SteamLoginSecure: cookie.Data.SteamLoginSecure,
			SessionId:        cookie.Data.SessionId,
		}
	}
	return nil
}

// submitVerificationCode 验证码提交
func (d *Dao) submitVerificationCode(clientId uint64, steamId uint64, confirmationType int32, code string) error {
	emailCode := &Protoc.EmailCode{
		ClientId: clientId,
		Steamid:  steamId,
		Code:     code,
		CodeType: confirmationType,
	}
	data, err := proto.Marshal(emailCode)
	if err != nil {
		return err
	}

	params := Param.Params{}
	params.SetString("input_protobuf_encoded", base64.StdEncoding.EncodeToString(data))
	req, err := d.NewRequest("POST", Constants.UpdateCode, strings.NewReader(params.Encode()))
	if err != nil {
		return err
	}
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Errors.ResponseError(resp.StatusCode)
	}
	eresult := resp.Header.Get("x-eresult")
	result, _ := strconv.Atoi(eresult)
	switch result {
	case 1:
		return nil // 登录成功
	case 29:
		return Errors.Error("验证码无效")
	case 84:
		return Errors.Error("提交验证码 请求过于频繁，请稍后再试")
	case 88:
		return Errors.Error("验证码输入错误")
	case 65:
		return Errors.Error("验证码输入错误")
	default:
		return Errors.Error("提交验证码时发生错误 x_eresult:" + eresult)
	}
}

// generateTokenCode 手机令牌校验
func (d *Dao) generateTokenCode(clientId uint64, requestId []byte, steamId uint64, confirmationType int32, sharedSecret string, interval float32) error {
	stime, err := d.SteamTime()
	if err != nil {
		return err
	}
	code := Utils.GenerateAuthCode(sharedSecret, stime)
	err = d.submitVerificationCode(clientId, steamId, confirmationType, code)
	if err != nil {
		return err
	}
	return d.afterVerificationLogin(clientId, steamId, requestId, interval)
}

// GetTokenCode 获取token Code
func (d *Dao) GetTokenCode(sharedSecret string) (string, error) {
	stime, err := d.SteamTime()
	if err != nil {
		return "", err
	}
	code := Utils.GenerateAuthCode(sharedSecret, stime)
	return code, nil
}

// EAuthSessionGuardType 二次验证类型枚举
// 参考 Steam 的 EAuthSessionGuardType 定义，用于解释 allowed_confirmations
const (
	guardTypeNone               int32 = 1 // 无需二次验证
	guardTypeEmailCode          int32 = 2 // 邮箱验证码
	guardTypeDeviceCode         int32 = 3 // 手机令牌验证码（TOTP）
	guardTypeDeviceConfirmation int32 = 4 // 手机 App 内点击确认
	guardTypeEmailConfirmation  int32 = 5 // 邮箱内点击确认
	guardTypeMachineToken       int32 = 6 // 机器授权令牌
)

// guardTypeName 返回验证类型的可读名称，用于日志和错误信息
func guardTypeName(t int32) string {
	switch t {
	case guardTypeNone:
		return "免验证"
	case guardTypeEmailCode:
		return "邮箱验证码"
	case guardTypeDeviceCode:
		return "手机令牌(TOTP)"
	case guardTypeDeviceConfirmation:
		return "手机App内确认"
	case guardTypeEmailConfirmation:
		return "邮箱内确认"
	case guardTypeMachineToken:
		return "机器授权令牌"
	default:
		return "未知类型(" + strconv.Itoa(int(t)) + ")"
	}
}

// handleConfirmations 从 allowed_confirmations 中挑选可用的验证方式并执行
// Steam 会一次性下发所有允许的验证方式，顺序不固定，必须按能力挑选而非只看第一个。
// 选择优先级：免验证 > 手机令牌TOTP > 机器授权 > 手机/邮箱确认 > 邮箱验证码
func (d *Dao) handleConfirmations(recv *Protoc.BeginAuthSessionViaCredentialsReceive, steamId uint64, requestId []byte, clientId uint64, sharedSecret string) error {
	interval := recv.Interval

	// 记录服务端下发的全部验证方式，便于排查
	names := make([]string, 0, len(recv.AllowedConfirmations))
	for _, item := range recv.AllowedConfirmations {
		names = append(names, guardTypeName(item.ConfirmationType))
	}
	Logger.Infof("账号 %s 可用的二次验证方式: %v (建议轮询间隔 %.1fs)", d.credentials.Username, names, interval)

	// 空列表表示服务端未要求任何二次验证，直接进入轮询
	if len(recv.AllowedConfirmations) == 0 {
		Logger.Infof("账号 %s 未下发二次验证方式，直接轮询登录结果", d.credentials.Username)
		return d.afterVerificationLogin(clientId, steamId, requestId, interval)
	}

	// 按优先级挑出第一个可以处理的类型
	for _, wanted := range []int32{
		guardTypeNone,
		guardTypeDeviceCode,
		guardTypeMachineToken,
		guardTypeDeviceConfirmation,
		guardTypeEmailConfirmation,
		guardTypeEmailCode,
	} {
		if !hasConfirmationType(recv.AllowedConfirmations, wanted) {
			continue
		}

		switch wanted {
		case guardTypeNone:
			// 无需任何验证，直接完成登录
			return d.afterVerificationLogin(clientId, steamId, requestId, interval)

		case guardTypeDeviceCode:
			// 手机令牌，用 sharedSecret 计算 TOTP
			if len(sharedSecret) < 10 {
				return Errors.Error("需要手机令牌验证码，但未提供可用的 sharedSecret")
			}
			return d.generateTokenCode(clientId, requestId, steamId, guardTypeDeviceCode, sharedSecret, interval)

		case guardTypeMachineToken:
			// 机器授权令牌由 Steam 自动校验，客户端只需继续轮询等待结果
			return d.afterVerificationLogin(clientId, steamId, requestId, interval)

		case guardTypeDeviceConfirmation:
			return Errors.Error("需要在手机 Steam App 内点击确认登录，无法自动化完成")

		case guardTypeEmailConfirmation:
			return Errors.Error("需要在邮箱内点击确认链接，无法自动化完成")

		case guardTypeEmailCode:
			return Errors.Error("需要邮箱验证码，功能暂未实现")
		}
	}

	return Errors.Error("未找到可用的二次验证方式，服务端下发: " + fmt.Sprint(names))
}

// hasConfirmationType 判断是否包含指定验证类型
func hasConfirmationType(list []*Protoc.Confirmation, want int32) bool {
	for _, item := range list {
		if item.ConfirmationType == want {
			return true
		}
	}
	return false
}

// beginAuthSessionViaCredentials 开始处理Auth登录问题
func (d *Dao) beginAuthSessionViaCredentials(sharedSecret string) error {
	timestamp, _ := strconv.ParseInt(d.credentials.RSATimeStamp, 10, 64)
	loginData := &Protoc.BeginAuthSessionViaCredentialsSend{
		AccountName:         d.credentials.Username,
		EncryptedPassword:   d.credentials.Password,
		EncryptionTimestamp: timestamp,
		RememberLogin:       false,
		Persistence:         1,
		WebsiteId:           "Store",
		DeviceDetails: &Protoc.DeviceDetails{
			DeviceFriendlyName: Constants.UserAgent,
			PlatformType:       2,
		},
		Language: 6,
	}
	data, err := proto.Marshal(loginData)
	if err != nil {
		return err
	}
	params := Param.Params{}
	params.SetString("input_protobuf_encoded", base64.StdEncoding.EncodeToString(data))
	req, err := d.NewRequest("POST", Constants.BeginAuthSessionViaCredentials, strings.NewReader(params.Encode()))
	if err != nil {
		return err
	}
	resp, err := d.RetryRequest(Constants.Tries, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Errors.ResponseError(resp.StatusCode)
	}
	eresult := resp.Header.Get("x-eresult")
	result, _ := strconv.Atoi(eresult)
	switch result {
	case 1:
		credentialsReceive := &Protoc.BeginAuthSessionViaCredentialsReceive{}
		buf := new(bytes.Buffer)
		if _, err = buf.ReadFrom(resp.Body); err != nil {
			return err
		}

		// 使用重试机制解析protobuf
		if err = protoUnmarshalWithRetry(buf.Bytes(), credentialsReceive, "beginAuthSessionViaCredentials", 3); err != nil {
			return err
		}
		// 判断是否需要二次验证
		steamId := credentialsReceive.SteamId
		requestId := credentialsReceive.RequestId
		clientId := credentialsReceive.ClientId
		return d.handleConfirmations(credentialsReceive, steamId, requestId, clientId, sharedSecret)
	case 5:
		return Errors.ErrWrongPassword
	case 84:
		return Errors.Error("请求过于频繁,请稍后再试")
	default:
		return Errors.Error("未捕获的异常,result:" + strconv.Itoa(result))
	}
	return Errors.Unavailable()
}

// encryptPassword 密码加密
func (d *Dao) encryptPassword(password string, spk *Model.SteamPublicKey) (string, error) {
	pk := new(rsa.PublicKey)
	exp, err := spk.Exponent()
	if err != nil {
		return "", Errors.Error(err.Error())
	}
	pk.E = int(exp)
	if pk.N, err = spk.Modulus(); err != nil {
		return "", Errors.Error(err.Error())
	}
	out, err := rsa.EncryptPKCS1v15(rand.Reader, pk, []byte(password))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out), nil
}

// Login Steam用户登录
// 执行完整的Steam登录流程，包括RSA加密密码和身份验证
// 参数：
//
//	username - Steam用户名
//	password - Steam密码（明文）
//	sharedSecret - Steam Guard共享密钥（用于生成验证码）
//
// 返回值：登录成功返回nil，失败返回错误信息
func (d *Dao) Login(username, password, sharedSecret string) error {
	// 1. 获取RSA公钥用于密码加密
	keySendReceive, err := d.getRSA(username)
	if err != nil {
		return err
	}

	Logger.Infof("获取RSA公钥用于密码加密成功")

	// 2. 使用RSA公钥加密密码
	encryptedPassword, err := d.encryptPassword(password, keySendReceive)
	if err != nil {
		return err
	}

	Logger.Infof("使用RSA公钥加密密码成功")

	// 3. 保存用户凭据信息
	d.credentials.Username = username
	d.credentials.Password = encryptedPassword
	d.credentials.RSATimeStamp = strconv.FormatUint(keySendReceive.Timestamp, 10)

	// 4. 开始通过凭据进行身份验证
	return d.beginAuthSessionViaCredentials(sharedSecret)
}

// SetLoginInfo 设置登录信息
func (d *Dao) SetLoginInfo(username, password, accessToken, countryCode string, cookies string) error {
	//keySendReceive, err := d.getRSA(username)
	//if err != nil {
	//	return err
	//}
	//encryptedPassword, err := d.encryptPassword(password, keySendReceive)
	//if err != nil {
	//	return err
	//}
	d.credentials.Username = username
	d.credentials.Password = password
	d.credentials.AccessToken = accessToken
	d.credentials.CountryCode = countryCode
	d.credentials.Language = "english"
	err := json.Unmarshal([]byte(cookies), &d.credentials.LoginCookies)
	if err != nil {
		return Errors.Error(err.Error())
	}
	return nil
}

// SetLoginInfoDirect 直接设置登录信息（用于恢复会话）
func (d *Dao) SetLoginInfoDirect(username string, steamID uint64, nickname string, countryCode string, accessToken string, refreshToken string, loginCookies map[string]*LoginCookie, steamOffset int64, steamLanguage string) {
	d.credentials.Username = username
	d.credentials.SteamID = steamID
	d.credentials.Nickname = nickname
	d.credentials.CountryCode = countryCode
	d.credentials.AccessToken = accessToken
	d.credentials.RefreshToken = refreshToken
	d.credentials.LoginCookies = loginCookies
	d.credentials.SteamOffset = steamOffset
	d.credentials.Language = steamLanguage
}

func (d *Dao) CheckAccountAvailable(steamId string) (bool, error) {
	// 创建GET请求
	req, err := d.NewRequest(http.MethodGet, Constants.CheckAccountAvailable, nil)
	if err != nil {
		return false, err
	}

	// 发送请求
	resp, err := d.RetryRequest(1, req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	// 检查响应状态
	if resp.StatusCode != http.StatusOK {
		return false, Errors.ResponseError(resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, err
	}

	fmt.Println(string(body))
	if strings.Contains(string(body), "You are able to use the Community Market") {
		fmt.Println("市场可用")
	} else {
		fmt.Println("市场不可用")
	}

	return true, nil
}
