package openiris

import (
	"log"
	"strings"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

func configuredGroup(chat telego.Chat) bool {
	return (chat.Type == telego.ChatTypeGroup || chat.Type == telego.ChatTypeSupergroup) && chat.ID != 0 && chat.ID == configuredChatID()
}

func configuredChatID() int64 {
	appCfgMu.RLock()
	defer appCfgMu.RUnlock()
	return allowedChatID
}

func Run() {
	initDB()
	initConfig()
	if strings.TrimSpace(botToken) == "" {
		if appCfg.XMPP.Enabled {
			startXMPPAdapter(appCfg.XMPP)
			log.Println("OpenIris запущен в режиме XMPP-only (bot.token не задан)")
			select {}
		}
		log.Fatal("bot.token is required")
	}
	// Financial bearer codes and bridge content must not enter debug logs.
	botOpts := []telego.BotOption{telego.WithDiscardLogger(), telego.WithAPICaller(newTelegramCaller())}
	if strings.TrimSpace(appCfg.Bot.APIBase) != "" {
		botOpts = append(botOpts, telego.WithAPIServer(strings.TrimRight(strings.TrimSpace(appCfg.Bot.APIBase), "/")))
	}
	bot, err := telego.NewBot(botToken, botOpts...)
	if err != nil {
		log.Fatal("Telegram: invalid bot settings")
	}
	globalTGBot = bot

	meUser, err = bot.GetMe()
	if err != nil {
		log.Fatal("Telegram: getMe failed")
	}
	xmpp, news := appCfg.XMPP, appCfg.News
	startXMPPAdapter(xmpp)
	startNewsWorker(bot, news)
	stopTimers := startIrisTimerWorker(bot)
	defer stopTimers()
	stopVotes := startIrisVoteWorker()
	defer stopVotes()

	updates, err := bot.UpdatesViaLongPolling(nil)
	if err != nil {
		log.Fatal("Telegram: polling failed")
	}
	bh, err := th.NewBotHandler(bot, updates)
	if err != nil {
		log.Fatal("Telegram: handler initialization failed")
	}
	defer bh.Stop()
	defer bot.StopLongPolling()

	bh.Handle(func(bot *telego.Bot, update telego.Update) {
		event := update.MyChatMember
		if !configuredGroup(event.Chat) {
			return
		}
		if event.NewChatMember.MemberStatus() == telego.MemberStatusMember || event.NewChatMember.MemberStatus() == telego.MemberStatusAdministrator {
			sendMsgPlain(bot, event.Chat.ID, "👋 | Привет! Я успешно добавлен")
		}
	}, th.AnyMyChatMember())

	bh.Handle(func(bot *telego.Bot, update telego.Update) {
		msg := update.Message
		if !configuredGroup(msg.Chat) {
			return
		}
		welcomeMsg := getConfiguredWelcomeMessage()

		for _, member := range msg.NewChatMembers {
			if member.IsBot {
				continue
			}
			uname := normalizeUsername(member.Username)
			ensureUserRecord(member.ID, msg.Chat.ID, uname, buildDisplayName(member.FirstName, member.LastName, member.Username))
			if enforceIrisAntispam(bot, msg.Chat, &member) {
				continue
			}
			if welcomeMsg != "" {
				sendMsg(bot, msg.Chat.ID, strings.ReplaceAll(welcomeMsg, "{user}", getMention(member.ID, member.FirstName)))
			}
		}
	}, func(u telego.Update) bool { return u.Message != nil && len(u.Message.NewChatMembers) > 0 })

	bh.Handle(handleMessage, func(u telego.Update) bool {
		if u.Message == nil {
			return false
		}
		m := u.Message
		return m.Text != "" || m.Caption != "" || len(m.Photo) > 0 || m.Document != nil ||
			m.Video != nil || m.VideoNote != nil || m.Voice != nil || m.Audio != nil ||
			m.Animation != nil || m.Sticker != nil
	})

	bh.Handle(handleIrisEditedMessage, func(u telego.Update) bool { return u.EditedMessage != nil })
	bh.Handle(handleCallbacks, func(u telego.Update) bool { return u.CallbackQuery != nil })

	log.Println("Бот успешно запущен и работает!")
	bh.Start()
}
