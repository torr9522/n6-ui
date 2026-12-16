package controller

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/logger"
	"github.com/torr9522/n6-ui/web/global"
	"github.com/torr9522/n6-ui/web/service"
	ssservice "github.com/torr9522/n6-ui/web/service/shadowsocks"
	"github.com/torr9522/n6-ui/web/session"
	"strconv"
)

type InboundController struct {
	inboundService service.InboundService
	xrayService    service.XrayService
}

func NewInboundController(g *gin.RouterGroup) *InboundController {
	a := &InboundController{}
	a.initRouter(g)
	a.startTask()
	return a
}

func (a *InboundController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/inbound")

	g.POST("/list", a.getInbounds)
	g.POST("/add", a.addInbound)
	g.POST("/del/:id", a.delInbound)
	g.POST("/update/:id", a.updateInbound)
	g.POST("/shadowsocks/key", a.generateShadowsocksKey)
}

func (a *InboundController) generateShadowsocksKey(c *gin.Context) {
	payload := struct {
		Method string `json:"method" form:"method"`
	}{}
	if err := c.ShouldBind(&payload); err != nil {
		jsonMsg(c, "生成 Shadowsocks 2022 密钥", err)
		return
	}
	key, err := ssservice.Generate2022Key(payload.Method)
	if err != nil {
		jsonMsg(c, "生成 Shadowsocks 2022 密钥", err)
		return
	}
	jsonObj(c, gin.H{
		"method":   ssservice.NormalizeMethod(payload.Method),
		"password": key,
	}, nil)
}

func (a *InboundController) startTask() {
	webServer := global.GetWebServer()
	c := webServer.GetCron()
	c.AddFunc("@every 10s", func() {
		if a.xrayService.IsNeedRestartAndSetFalse() {
			err := a.xrayService.RestartXray(false)
			if err != nil {
				logger.Error("restart xray failed:", err)
			}
		}
	})
}

func (a *InboundController) getInbounds(c *gin.Context) {
	user := session.GetLoginUser(c)
	inbounds, err := a.inboundService.GetInbounds(user.Id)
	if err != nil {
		jsonMsg(c, "get", err)
		return
	}
	jsonObj(c, inbounds, nil)
}

func (a *InboundController) addInbound(c *gin.Context) {
	inbound := &model.Inbound{}
	err := c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, "add", err)
		return
	}
	user := session.GetLoginUser(c)
	inbound.UserId = user.Id
	inbound.Enable = true
	inbound.Tag = fmt.Sprintf("inbound-%v", inbound.Port)
	err = a.inboundService.AddInbound(inbound)
	jsonMsg(c, "add", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) delInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "delete", err)
		return
	}
	err = a.inboundService.DelInbound(id)
	jsonMsg(c, "delete", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) updateInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, "update", err)
		return
	}
	inbound := &model.Inbound{
		Id: id,
	}
	err = c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, "update", err)
		return
	}
	err = a.inboundService.UpdateInbound(inbound)
	jsonMsg(c, "update", err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

