package openiris

import (
	"fmt"
	"log"
	"strings"

	"github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"
)

func Run() {
	initDB()
	initConfig()
	startXMPPAdapter(appCfg.XMPP)
	if strings.TrimSpace(botToken) == "" {
		if appCfg.XMPP.Enabled {
			log.Println("OpenIris запущен в режиме XMPP-only (bot.token не задан)")
			select {}
		}
		log.Fatal("bot.token is required")
	}
	// Financial bearer codes and bridge content must not enter debug logs.
	botOpts := []telego.BotOption{telego.WithDefaultLogger(false, true), telego.WithAPICaller(newTelegramCaller())}
	if strings.TrimSpace(appCfg.Bot.APIBase) != "" {
		botOpts = append(botOpts, telego.WithAPIServer(strings.TrimRight(strings.TrimSpace(appCfg.Bot.APIBase), "/")))
	}
	bot, err := telego.NewBot(botToken, botOpts...)
	if err != nil {
		log.Fatal(err)
	}
	globalTGBot = bot
	startNewsWorker(bot, appCfg.News)

	meUser, err = bot.GetMe()
	if err != nil {
		log.Fatal(err)
	}
	stopTimers := startIrisTimerWorker(bot)
	defer stopTimers()
	stopVotes := startIrisVoteWorker()
	defer stopVotes()

	updates, err := bot.UpdatesViaLongPolling(nil)
	if err != nil {
		log.Fatal(err)
	}
	bh, err := th.NewBotHandler(bot, updates)
	if err != nil {
		log.Fatal(err)
	}
	defer bh.Stop()
	defer bot.StopLongPolling()

	bh.Handle(func(bot *telego.Bot, update telego.Update) {
		link := fmt.Sprintf("https://t.me/%s?startgroup=true&admin=restrict_members+ban_users+delete_messages+invite_users+pin_messages", meUser.Username)
		kb := tu.InlineKeyboard(tu.InlineKeyboardRow(tu.InlineKeyboardButton("➕ Добавить в группу").WithURL(link)))
		_, _ = bot.SendMessage(
			tu.Message(
				tu.ID(update.Message.Chat.ID),
				"Привет! Для продолжения добавь меня в свою группу.\n\n<b>Мне понадобятся права на:</b>\n- Удаление сообщений\n- Блокировку и ограничение пользователей\n- Закрепление сообщений\n- Управление администраторами",
			).WithReplyMarkup(kb).WithParseMode(telego.ModeHTML),
		)
	}, func(u telego.Update) bool {
		return u.Message != nil && u.Message.Chat.Type == telego.ChatTypePrivate && strings.HasPrefix(u.Message.Text, "/start")
	})

	bh.Handle(func(bot *telego.Bot, update telego.Update) {
		event := update.MyChatMember
		if event.Chat.Type != telego.ChatTypeGroup && event.Chat.Type != telego.ChatTypeSupergroup {
			return
		}
		if event.NewChatMember.MemberStatus() == telego.MemberStatusMember || event.NewChatMember.MemberStatus() == telego.MemberStatusAdministrator {
			sendMsgPlain(bot, event.Chat.ID, "👋 | Привет! Я успешно добавлен")
		}
	}, th.AnyMyChatMember())

	bh.Handle(func(bot *telego.Bot, update telego.Update) {
		msg := update.Message
		if msg.Chat.Type != telego.ChatTypeGroup && msg.Chat.Type != telego.ChatTypeSupergroup {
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
