package openiris

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

func handleMessage(bot *telego.Bot, update telego.Update) {
	msg := update.Message
	if msg == nil || msg.From == nil || msg.From.IsBot {
		return
	}
	if msg.Chat.Type == telego.ChatTypePrivate {
		handleIrisPrivateEconomy(bot, msg)
		return
	}
	if !configuredGroup(msg.Chat) {
		return
	}
	if err := indexIrisMessage(msg, time.Now()); err != nil {
		log.Printf("message index: %v", err)
	}
	if enforceIrisAntispam(bot, msg.Chat, msg.From) {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, time.Now())
		return
	}
	if processIrisMessageFilters(bot, msg) {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, time.Now())
		return
	}
	sensitive := telegramSensitive(msg)
	if !sensitive {
		rememberQuoteMessage(msg, time.Now())
	}
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	if msg.Text != "" {
		updateUserActivity(msg.From.ID, msg.Chat.ID, msg.From.Username, buildDisplayName(msg.From.FirstName, msg.From.LastName, msg.From.Username))
	}
	ctx := update.Context()
	// A leading @ is never authorization to execute a command, even in a reply.
	if mentionAIEnabled && localChat.handleMention(ctx, bot, msg, username) {
		return
	}
	if sensitive {
		// Do not let a command echo a credential (for example as a reason
		// or a quote). Keep the dedicated link/check handlers available.
		text := normalizeIrisCommand(msg.Text, username)
		if irisExtensionKey(text) == "checks" || firstField(text) == "привязать" {
			dispatchIrisText(bot, msg, msg.Text)
		} else if mentionAIEnabled && localChat.replies.matches(msg, time.Now()) {
			localChat.answer(ctx, bot, msg, strings.TrimSpace(chatText(msg)))
		}
		return
	}
	if msg.Text != "" && (handlePendingAdminPanelAction(bot, msg) || handleBridgeUtilityCommand(bot, msg) || dispatchIrisText(bot, msg, msg.Text)) {
		return
	}
	if mentionAIEnabled && localChat.replies.matches(msg, time.Now()) {
		localChat.answer(ctx, bot, msg, strings.TrimSpace(chatText(msg)))
		return
	}
	bridgeForwardTGToXMPP(ctx, bot, msg)
}

// Edits are checked for filter violations but never replay commands, accrue
// activity, or create another bridge message.
func handleIrisEditedMessage(bot *telego.Bot, update telego.Update) {
	msg := update.EditedMessage
	if msg == nil || msg.From == nil || !configuredGroup(msg.Chat) {
		return
	}
	if err := indexIrisMessage(msg, time.Now()); err != nil {
		log.Printf("edited message index: %v", err)
	}
	if enforceIrisAntispam(bot, msg.Chat, msg.From) {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, time.Now())
		return
	}
	if processIrisMessageFilters(bot, msg) {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, time.Now())
		return
	}
	if telegramSensitive(msg) {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, time.Now())
		return
	}
	rememberQuoteMessage(msg, time.Now())
}

func dispatchIrisText(bot *telego.Bot, msg *telego.Message, input string) bool {
	botUsername := ""
	if meUser != nil {
		botUsername = meUser.Username
	}
	text := normalizeIrisCommand(input, botUsername)
	msg = irisNormalizedMessage(msg, text)
	textLow := strings.ToLower(text)
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return false
	}
	cmd := strings.ToLower(parts[0])
	if cmd == "привязать" {
		handleTelegramLinkCommand(bot, msg, parts)
		return true
	}
	commandKey := identifyCommandKey(textLow, cmd)
	if handleIrisExtension(bot, msg, text) {
		return true
	}
	if isPunishment(cmd) {
		// Telegram can attach the topic creation service message as a
		// parent even when no person was selected as a reply target.
		if parent := msg.ReplyToMessage; parent != nil && parent.ForumTopicCreated != nil {
			copy := *msg
			copy.ReplyToMessage = nil
			msg = &copy
		}
		if !punishmentTarget(msg, text) {
			return true
		}
	}

	if handleBuiltinRPCommand(bot, msg, cmd) {
		return true
	}

	if handleCustomRPCommand(bot, msg, cmd) {
		return true
	}

	return dispatchPrimaryCommand(bot, msg, text, textLow, cmd, parts, commandKey)
}

func handleBuiltinRPCommand(bot *telego.Bot, msg *telego.Message, cmd string) bool {
	rpAction, ok := configuredRP(cmd)
	if !ok || msg.ReplyToMessage == nil || msg.ReplyToMessage.From == nil {
		return false
	}
	if !canUseCommand(bot, msg, "rp_builtin") {
		return true
	}
	sName := getDisplayName(msg.From.ID, msg.Chat.ID, msg.From.FirstName)
	tName := getDisplayName(msg.ReplyToMessage.From.ID, msg.Chat.ID, msg.ReplyToMessage.From.FirstName)
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("🎭 | %s %s %s", getMention(msg.From.ID, sName), rpAction, getMention(msg.ReplyToMessage.From.ID, tName)))
	return true
}

func handleCustomRPCommand(bot *telego.Bot, msg *telego.Message, cmd string) bool {
	if msg.ReplyToMessage == nil || msg.ReplyToMessage.From == nil {
		return false
	}
	if !canUserAccessCommand(msg.Chat.ID, msg.From.ID, "rp_custom", bot) {
		return false
	}

	rows, err := db.Query("SELECT trigger_name, action_text, emoji FROM custom_rp WHERE chat_id = ? AND (user_id = ? OR user_id = ?)", msg.Chat.ID, msg.From.ID, getSpouse(msg.From.ID, msg.Chat.ID))
	if err != nil {
		return false
	}
	defer rows.Close()

	for rows.Next() {
		var triggerName, actionText, emoji string
		if rows.Scan(&triggerName, &actionText, &emoji) != nil || strings.ToLower(triggerName) != cmd {
			continue
		}
		sName := getDisplayName(msg.From.ID, msg.Chat.ID, msg.From.FirstName)
		tName := getDisplayName(msg.ReplyToMessage.From.ID, msg.Chat.ID, msg.ReplyToMessage.From.FirstName)
		safeText := strings.ReplaceAll(strings.ReplaceAll(actionText, "<", "&lt;"), ">", "&gt;")
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("%s | %s %s %s", emoji, getMention(msg.From.ID, sName), safeText, getMention(msg.ReplyToMessage.From.ID, tName)))
		return true
	}
	return false
}

func handlePanel(bot *telego.Bot, msg *telego.Message, parts []string) {
	sendToPrivate := len(parts) > 1 && strings.EqualFold(parts[1], "лс")

	if msg.Chat.Type == telego.ChatTypePrivate {
		if !canUserAccessCommand(allowedChatID, msg.From.ID, "panel", bot) {
			sendMsg(bot, msg.Chat.ID, "❌ | Вы не администратор.")
			return
		}
		rank := getUserRank(msg.From.ID, allowedChatID, bot)
		kb := panelMainKeyboard(allowedChatID, true, rank == 5 || msg.From.ID == vipAdminID)
		bot.SendMessage(tu.Message(tu.ID(msg.Chat.ID), "⚙️ <b>Панель управления</b>").WithReplyMarkup(kb).WithParseMode(telego.ModeHTML))
		return
	}

	rank := getUserRank(msg.From.ID, msg.Chat.ID, bot)
	if !canUserAccessCommand(msg.Chat.ID, msg.From.ID, "panel", bot) {
		sendMsg(bot, msg.Chat.ID, "🚫 | Нет доступа.")
		return
	}

	if sendToPrivate {
		kb := panelMainKeyboard(msg.Chat.ID, true, rank == 5 || msg.From.ID == vipAdminID)
		if _, err := bot.SendMessage(tu.Message(tu.ID(msg.From.ID), "⚙️ <b>Панель управления</b>").WithReplyMarkup(kb).WithParseMode(telego.ModeHTML)); err != nil {
			sendMsg(bot, msg.Chat.ID, "❌ | Не удалось отправить панель в ЛС. Напишите боту в личку и попробуйте снова.")
			return
		}
		_ = bot.DeleteMessage(&telego.DeleteMessageParams{ChatID: tu.ID(msg.Chat.ID), MessageID: msg.MessageID})
		return
	}

	kb := panelMainKeyboard(msg.Chat.ID, false, rank == 5 || msg.From.ID == vipAdminID)
	bot.SendMessage(tu.Message(tu.ID(msg.Chat.ID), "⚙️ <b>Панель управления</b>").WithReplyMarkup(kb).WithParseMode(telego.ModeHTML))
}
