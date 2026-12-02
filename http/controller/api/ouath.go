package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/request/api"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	apiResp "github.com/lejianwen/rustdesk-api/v2/http/response/api"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

type Oauth struct {
}

// OidcAuth
// @Tags Oauth
// @Summary OidcAuth
// @Description OidcAuth
// @Accept  json
// @Produce  json
// @Success 200 {object} apiResp.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/auth [post]
func (o *Oauth) OidcAuth(c *gin.Context) {
	f := &api.OidcAuthRequest{}
	err := c.ShouldBindJSON(&f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !oidcProviderAllowed(&global.Config.DeviceIdentity, f.Op) {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+": unsupported OIDC provider")
		return
	}
	enterprise := isEnterpriseWindowsCandidate(&global.Config.DeviceIdentity, f)
	if enterprise {
		canonicalUUID, err := service.NormalizeMachineUUID(f.Uuid)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "ParamsError")+": machine UUID is required")
			return
		}
		f.Uuid = canonicalUUID
		if f.Op != global.Config.DeviceIdentity.FeishuOidcOp {
			response.Error(c, response.TranslateMsg(c, "ParamsError")+": unsupported OIDC provider")
			return
		}
	}

	oauthService := service.AllService.OauthService

	err, state, verifier, nonce, url := oauthService.BeginAuth(f.Op, enterprise)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Id:         f.Id,
		Op:         f.Op,
		Uuid:       f.Uuid,
		DeviceName: f.DeviceInfo.Name,
		DeviceOs:   f.DeviceInfo.Os,
		DeviceType: f.DeviceInfo.Type,
		Verifier:   verifier,
		Nonce:      nonce,
		Enterprise: enterprise,
	}, 5*60)
	//fmt.Println("code url", code, url)
	c.JSON(http.StatusOK, gin.H{
		"code": state,
		"url":  url,
	})
}

func (o *Oauth) OidcAuthQueryPre(c *gin.Context) (*model.User, *model.UserToken) {
	u, ut, _, _ := o.oidcAuthQueryPre(c)
	return u, ut
}

func (o *Oauth) oidcAuthQueryPre(c *gin.Context) (*model.User, *model.UserToken, *model.DeviceIdentity, string) {
	var u *model.User
	var ut *model.UserToken
	q := &api.OidcAuthQuery{}

	// 解析查询参数并处理错误
	if err := c.ShouldBindQuery(q); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+": "+err.Error())
		return nil, nil, nil, ""
	}

	// 获取 OAuth 缓存
	v := service.AllService.OauthService.GetOauthCache(q.Code)
	if v == nil {
		response.Error(c, response.TranslateMsg(c, "OauthExpired"))
		return nil, nil, nil, ""
	}

	// 如果 UserId 为 0，说明还在授权中
	if v.UserId == 0 {
		//fix: 1.4.2 webclient oidc
		c.JSON(http.StatusOK, gin.H{"message": "Authorization in progress, please login and bind", "error": "No authed oidc is found"})
		return nil, nil, nil, ""
	}
	// 获取用户信息
	u = service.AllService.UserService.InfoById(v.UserId)
	if u == nil || u.Id == 0 {
		response.Error(c, response.TranslateMsg(c, "UserNotFound"))
		return nil, nil, nil, ""
	}
	if !service.AllService.UserService.CheckUserEnable(u) {
		response.Error(c, response.TranslateMsg(c, "UserDisabled"))
		return nil, nil, nil, ""
	}

	// 创建登录日志并生成用户令牌
	loginLog := &model.LoginLog{
		UserId:   u.Id,
		Client:   v.DeviceType,
		DeviceId: v.Id,
		Uuid:     v.Uuid,
		Ip:       c.ClientIP(),
		Type:     model.LoginLogTypeOauth,
		Platform: v.DeviceOs,
	}
	var identity *model.DeviceIdentity
	var credential string
	if v.Enterprise {
		if service.AllService.DeviceIdentityService == nil {
			response.Error(c, response.TranslateMsg(c, "LoginFailed"))
			return nil, nil, nil, ""
		}
		var err error
		ut, identity, credential, err = service.AllService.DeviceIdentityService.LoginWithDeviceIdentity(u, loginLog)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "LoginFailed"))
			return nil, nil, nil, ""
		}
	} else {
		ut = service.AllService.UserService.Login(u, loginLog)
	}

	if ut == nil {
		response.Error(c, response.TranslateMsg(c, "LoginFailed"))
		return nil, nil, nil, ""
	}
	// Consume the one-time OAuth result only after token and managed identity commit.
	service.AllService.OauthService.DeleteOauthCache(q.Code)

	// 返回用户令牌
	return u, ut, identity, credential
}

// OidcAuthQuery
// @Tags Oauth
// @Summary OidcAuthQuery
// @Description OidcAuthQuery
// @Accept  json
// @Produce  json
// @Success 200 {object} apiResp.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/auth-query [get]
func (o *Oauth) OidcAuthQuery(c *gin.Context) {
	u, ut, identity, _ := o.oidcAuthQueryPre(c)
	if u == nil || ut == nil {
		return
	}
	res := apiResp.LoginRes{
		AccessToken: ut.Token,
		Type:        "access_token",
		User:        *(&apiResp.UserPayload{}).FromUser(u),
	}
	if identity != nil {
		res.Device = &apiResp.DeviceIdentityPayload{RustdeskId: identity.RustdeskId, PasswordVersion: identity.CredentialVersion, Status: identity.Status}
	}
	c.JSON(http.StatusOK, res)
}

func isEnterpriseWindowsCandidate(cfg *config.DeviceIdentity, request *api.OidcAuthRequest) bool {
	if !cfg.Enabled {
		return false
	}
	platform := strings.ToLower(strings.TrimSpace(request.DeviceInfo.Os))
	if platform == "windows" {
		return request.DeviceInfo.Type == cfg.EnterpriseClientType
	}
	return isManagedDesktopPlatform(platform) && request.DeviceInfo.Type == "enterprise-macos"
}

func isManagedDesktopPlatform(platform string) bool {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "windows", "macos", "mac os", "mac":
		return true
	default:
		return false
	}
}

func oidcProviderAllowed(cfg *config.DeviceIdentity, op string) bool {
	return !cfg.Enabled || op == cfg.FeishuOidcOp
}

func isEnterpriseWindowsRequest(cfg *config.DeviceIdentity, request *api.OidcAuthRequest) bool {
	return isEnterpriseWindowsCandidate(cfg, request) && strings.TrimSpace(request.Uuid) != ""
}

// OauthCallback 回调
// @Tags Oauth
// @Summary OauthCallback
// @Description OauthCallback
// @Accept  json
// @Produce  json
// @Success 200 {object} apiResp.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/callback [get]
func (o *Oauth) OauthCallback(c *gin.Context) {
	state := c.Query("state")
	if state == "" {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message":     "ParamIsEmpty",
			"sub_message": "state",
		})
		return
	}
	cacheKey := state
	oauthService := service.AllService.OauthService
	//从缓存中获取
	oauthCache := oauthService.GetOauthCache(cacheKey)
	if oauthCache == nil {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "OauthExpired",
		})
		return
	}
	nonce := oauthCache.Nonce
	op := oauthCache.Op
	action := oauthCache.Action
	verifier := oauthCache.Verifier
	var user *model.User
	// 获取用户信息
	code := c.Query("code")
	err, oauthUser := oauthService.Callback(code, verifier, op, nonce)
	if err != nil {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message":     "OauthFailed",
			"sub_message": err.Error(),
		})
		return
	}
	userId := oauthCache.UserId
	openid := oauthUser.OpenId
	if action == service.OauthActionTypeBind {

		//fmt.Println("bind", ty, userData)
		// 检查此openid是否已经绑定过
		utr := oauthService.UserThirdInfo(op, openid)
		if utr.UserId > 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBindOtherUser",
			})
			return
		}
		//绑定
		user = service.AllService.UserService.InfoById(userId)
		if user == nil {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "ItemNotFound",
			})
			return
		}
		//绑定
		err := oauthService.BindOauthUser(userId, oauthUser, op)
		if err != nil {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "BindFail",
			})
			return
		}
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "BindSuccess",
		})
		return

	} else if action == service.OauthActionTypeLogin {
		//登录
		if userId != 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBeenSuccess",
			})
			return
		}
		oauthConfig := oauthService.InfoByOp(op)
		user = service.AllService.UserService.InfoByOauthId(op, openid)
		if oauthConfig.OauthType == model.OauthTypeFeishu && oauthConfig.AutoRegister != nil && *oauthConfig.AutoRegister {
			err, user = service.AllService.UserService.RegisterByOauth(oauthUser, op)
			if err != nil {
				c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
					"message": err.Error(),
				})
				return
			}
		} else if user == nil {
			if !*oauthConfig.AutoRegister {
				//c.String(http.StatusInternalServerError, "还未绑定用户，请先绑定")
				oauthCache.UpdateFromOauthUser(oauthUser)
				c.Redirect(http.StatusFound, "/_admin/#/oauth/bind/"+cacheKey)
				return
			}

			//自动注册
			err, user = service.AllService.UserService.RegisterByOauth(oauthUser, op)
			if err != nil {
				c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
					"message": err.Error(),
				})
				return
			}
		}
		oauthCache.UserId = user.Id
		oauthService.SetOauthCache(cacheKey, oauthCache, 0)
		// 如果是webadmin，登录成功后跳转到webadmin
		if oauthCache.DeviceType == model.LoginLogClientWebAdmin {
			/*service.AllService.UserService.Login(u, &model.LoginLog{
				UserId:   u.Id,
				Client:   "webadmin",
				Uuid:     "", //must be empty
				Ip:       c.ClientIP(),
				Type:     model.LoginLogTypeOauth,
				Platform: oauthService.DeviceOs,
			})*/
			c.Redirect(http.StatusFound, "/_admin/#/")
			return
		}
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "OauthSuccess",
		})
		return
	} else {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "ParamsError",
		})
		return
	}

}

type MessageParams struct {
	Lang  string `json:"lang" form:"lang"`
	Title string `json:"title" form:"title"`
	Msg   string `json:"msg" form:"msg"`
}

func (o *Oauth) Message(c *gin.Context) {
	mp := &MessageParams{}
	if err := c.ShouldBindQuery(mp); err != nil {
		return
	}
	localizer := global.Localizer(mp.Lang)
	res := ""
	if mp.Title != "" {
		title, err := localizer.LocalizeMessage(&i18n.Message{
			ID: mp.Title,
		})
		if err == nil {
			res = utils.StringConcat(";title='", title, "';")
		}

	}
	if mp.Msg != "" {
		msg, err := localizer.LocalizeMessage(&i18n.Message{
			ID: mp.Msg,
		})
		if err == nil {
			res = utils.StringConcat(res, "msg = '", msg, "';")
		}
	}

	//返回js内容
	c.Header("Content-Type", "application/javascript")
	c.String(http.StatusOK, res)
}
