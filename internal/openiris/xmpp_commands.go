package openiris

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

var globalXMPPClient *xmppClient

func startXMPPAdapter(cfg xmppConfig) {
	if !cfg.Enabled {
		return
	}
	client, err := newXMPPClient(cfg, handleXMPPMessage)
	if err != nil {
		logPrintf("xmpp: disabled (invalid configuration)")
		return
	}
	globalXMPPClient = client
	client.Start()
}

func logPrintf(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
}

func xmppUserKey(bareJID, nick string) string {
	if strings.TrimSpace(bareJID) != "" {
		return strings.ToLower(strings.TrimSpace(bareJID))
	}
	return "nick:" + strings.ToLower(strings.TrimSpace(nick))
}

func lookupLinkedTGUserID(xmppKey string) int64 {
	var tgID int64
	if err := db.QueryRow("SELECT tg_user_id FROM user_links WHERE xmpp_key = ?", xmppKey).Scan(&tgID); err == nil {
		return tgID
	}
	return 0
}

func xmppEffectiveUserID(xmppKey string) int64 {
	if tgID := lookupLinkedTGUserID(xmppKey); tgID != 0 {
		return tgID
	}
	return xmppSyntheticUserID(xmppKey)
}

func xmppResolveUserID(chatID int64, target string) (int64, string, string) {
	clean := strings.TrimPrefix(strings.TrimSpace(target), "@")
	if globalXMPPClient != nil {
		if m, ok := globalXMPPClient.MemberByNick(clean); ok {
			key := xmppUserKey(m.BareJID, m.Nick)
			return xmppEffectiveUserID(key), m.Nick, m.BareJID
		}
	}
	if uid := resolveUser(chatID, clean); uid != 0 {
		return uid, clean, ""
	}
	if strings.Contains(clean, "@") {
		key := strings.ToLower(clean)
		return xmppEffectiveUserID(key), clean, key
	}
	key := "nick:" + strings.ToLower(clean)
	return xmppEffectiveUserID(key), clean, ""
}

func generateLinkCode() string {
	return fmt.Sprintf("%06d", rand.Intn(1000000))
}

func handleTelegramLinkCommand(bot *telego.Bot, msg *telego.Message, parts []string) {
	if len(parts) < 2 {
		code := generateLinkCode()
		expires := time.Now().Add(5 * time.Minute).Unix()
		_, _ = db.Exec("DELETE FROM link_codes WHERE expires_at < ? OR tg_user_id = ?", time.Now().Unix(), msg.From.ID)
		_, _ = db.Exec("INSERT INTO link_codes (code, tg_user_id, xmpp_key, expires_at) VALUES (?, ?, '', ?)", code, msg.From.ID, expires)
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("🔗 | Код привязки (5 мин): <code>%s</code>\nОтправь в XMPP: <code>привязать %s</code>", code, code))
		return
	}
	code := strings.TrimSpace(parts[1])
	var xmppKey string
	var expires int64
	if err := db.QueryRow("SELECT xmpp_key, expires_at FROM link_codes WHERE code = ?", code).Scan(&xmppKey, &expires); err != nil || xmppKey == "" || expires < time.Now().Unix() {
		sendMsg(bot, msg.Chat.ID, "❌ | Неверный или просроченный код.")
		return
	}
	_, _ = db.Exec("INSERT OR REPLACE INTO user_links (xmpp_key, tg_user_id, linked_at) VALUES (?, ?, ?)", xmppKey, msg.From.ID, time.Now().Format(time.RFC3339))
	_, _ = db.Exec("DELETE FROM link_codes WHERE code = ?", code)
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("✅ | Аккаунт XMPP (<code>%s</code>) привязан! Теперь профиль, ранг, баланс, брак, клан и варны общие.", xmppKey))
}

func xmppIsAdmin(userID, chatID int64, member xmppMember, hasMember bool) bool {
	if userID == vipAdminID && vipAdminID != 0 {
		return true
	}
	if hasMember && (member.Affiliation == "owner" || member.Affiliation == "admin" || member.Role == "moderator") {
		return true
	}
	var rank int
	if err := db.QueryRow("SELECT rank FROM users WHERE user_id = ? AND chat_id = ?", userID, chatID).Scan(&rank); err == nil && rank >= 3 {
		return true
	}
	return false
}

func xmppReply(text string) {
	if globalXMPPClient != nil {
		_ = globalXMPPClient.SendRoom(text)
	}
}

func handleXMPPMessage(msg xmppIncoming) {
	client := globalXMPPClient
	if client == nil || msg.Room != client.room || msg.Nick == "" || strings.EqualFold(msg.Nick, client.nick) || msg.Encrypted {
		return
	}
	if prompt, addressed := xmppAddress(msg.Body, client.nick); addressed {
		if mentionAIEnabled {
			localChat.startXMPP(client, msg, prompt)
		}
		return
	}
	if containsCredential(msg.Nick, msg.OOBURL) || (firstField(msg.Body) != "привязать" && containsCredential(msg.Body)) {
		return
	}
	chatID := configuredChatID()
	userKey := xmppUserKey(msg.BareJID, msg.Nick)
	userID := xmppEffectiveUserID(userKey)
	username := msg.Nick
	if msg.BareJID != "" {
		username = msg.BareJID
	}
	updateUserActivity(userID, chatID, username, msg.Nick)

	text := strings.TrimSpace(msg.Body)
	textLow := strings.ToLower(text)
	parts := strings.Fields(text)
	if len(parts) == 0 {
		bridgeForwardXMPPToTG(msg)
		return
	}
	cmd := strings.ToLower(parts[0])
	if isPunishment(cmd) {
		if len(parts) < 2 {
			return
		}
		target := strings.TrimPrefix(parts[1], "@")
		member, found := client.MemberByNick(target)
		if found {
			parts[1] = member.Nick
		} else if cmd != "бан" || !strings.Contains(target, "@") {
			return
		}
	}
	client.mu.Lock()
	senderMember, hasSenderMember := client.members[msg.Nick]
	client.mu.Unlock()
	isAdmin := xmppIsAdmin(userID, chatID, senderMember, hasSenderMember)

	if rpAction, ok := configuredRP(cmd); ok && len(parts) >= 2 {
		targetNick := strings.Join(parts[1:], " ")
		xmppReply(fmt.Sprintf("🎭 | %s %s %s", msg.Nick, rpAction, targetNick))
		return
	}

	if len(parts) >= 2 {
		rows, err := db.Query("SELECT trigger_name, action_text, emoji FROM custom_rp WHERE chat_id = ? AND (user_id = ? OR user_id = ?)", chatID, userID, getSpouse(userID, chatID))
		if err == nil {
			for rows.Next() {
				var triggerName, actionText, emoji string
				if rows.Scan(&triggerName, &actionText, &emoji) == nil && strings.ToLower(triggerName) == cmd {
					rows.Close()
					xmppReply(fmt.Sprintf("%s | %s %s %s", emoji, msg.Nick, actionText, strings.Join(parts[1:], " ")))
					return
				}
			}
			rows.Close()
		}
	}

	switch {
	case cmd == "привязать":
		if len(parts) < 2 {
			code := generateLinkCode()
			expires := time.Now().Add(5 * time.Minute).Unix()
			_, _ = db.Exec("DELETE FROM link_codes WHERE expires_at < ? OR xmpp_key = ?", time.Now().Unix(), userKey)
			_, _ = db.Exec("INSERT INTO link_codes (code, tg_user_id, xmpp_key, expires_at) VALUES (?, 0, ?, ?)", code, userKey, expires)
			xmppReply(fmt.Sprintf("🔗 | Код привязки (5 мин): %s\nОтправь в Telegram: привязать %s", code, code))
			return
		}
		code := strings.TrimSpace(parts[1])
		var tgID int64
		var expires int64
		if err := db.QueryRow("SELECT tg_user_id, expires_at FROM link_codes WHERE code = ?", code).Scan(&tgID, &expires); err != nil || tgID == 0 || expires < time.Now().Unix() {
			xmppReply("❌ | Неверный или просроченный код.")
			return
		}
		_, _ = db.Exec("INSERT OR REPLACE INTO user_links (xmpp_key, tg_user_id, linked_at) VALUES (?, ?, ?)", userKey, tgID, time.Now().Format(time.RFC3339))
		_, _ = db.Exec("DELETE FROM link_codes WHERE code = ?", code)
		xmppReply("✅ | Аккаунт привязан к Telegram! Теперь профиль, ранг, баланс, брак, клан, кружки и варны общие.")
		return

	case cmd == "пинг":
		xmppReply("🏓 | Понг! (XMPP + TG)")
		return

	case cmd == "инфо":
		xmppReply("ℹ️ openiris-ng\nЛицензия: GPL v3.0\nАвтор: @qvkap\nФорк: kappucin/openiris\nhttps://github.com/qvkap/openiris-ng")
		return

	case cmd == "помощь":
		xmppReply(
			"📖 OpenIris (XMPP + TG, общая БД):\n" +
				"• привязать [код] — связать XMPP и Telegram профиль\n" +
				"• пинг / инфо / чат инфо / правила / +правила / +приветствие\n" +
				"• кто я / кто ты <ник> (+ график!) / ник / +ник / описание / +описание\n" +
				"• кто админ / кто вип / вип / +вип / -вип / +випэмодзи / +ранг (или повысить)\n" +
				"• ферма / +реп / -реп / топ реп / рейтинг\n" +
				"• брак / развод / браки / подарить <подарок> <ник>\n" +
				"• кланы / мой клан / создать клан / удалить клан / +клан / -клан / участники клана\n" +
				"• кружки / создать кружок / +кружок / -кружок\n" +
				"• RP: обнять/поцеловать/ударить/погладить/убить/казнить + +командарп / мои рп\n" +
				"• Модерация: кик/бан/разбан/мут/размут/варн/снять варн/снять все варны/банлист/мутлист/варнлист/киклист",
		)
		return

	case textLow == "чат инфо":
		var usersCount, bansCount, warnsCount, marriagesCount, clansCount int
		_ = db.QueryRow("SELECT COUNT(*) FROM users WHERE chat_id = ?", chatID).Scan(&usersCount)
		_ = db.QueryRow("SELECT COUNT(*) FROM bans WHERE chat_id = ?", chatID).Scan(&bansCount)
		_ = db.QueryRow("SELECT COUNT(*) FROM warns WHERE chat_id = ?", chatID).Scan(&warnsCount)
		_ = db.QueryRow("SELECT COUNT(*) FROM marriages WHERE chat_id = ?", chatID).Scan(&marriagesCount)
		_ = db.QueryRow("SELECT COUNT(*) FROM clans WHERE chat_id = ?", chatID).Scan(&clansCount)
		cfg := getChatConfigSnapshot()
		xmppReply(fmt.Sprintf(
			"📊 Чат инфо:\n👥 Участников в БД: %d\n🔨 Банов: %d | ⚠️ Варнов: %d\n💍 Браков: %d | 🏰 Кланов: %d\n⚙️ Лимит варнов: %d (%s)",
			usersCount, bansCount, warnsCount, marriagesCount, clansCount, cfg.WarnLimit, cfg.WarnAction,
		))
		return

	case textLow == "правила":
		rules := getConfiguredRules()
		if rules == "" {
			xmppReply("📜 Правила ещё не установлены.")
		} else {
			xmppReply("📜 Правила чата:\n" + rules)
		}
		return

	case strings.HasPrefix(textLow, "+правила "):
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		_ = setConfiguredRules(strings.TrimSpace(text[len("+правила"):]))
		xmppReply("✅ | Правила обновлены (общие с Telegram).")
		return

	case strings.HasPrefix(textLow, "+приветствие "):
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		_ = setConfiguredWelcomeMessage(strings.TrimSpace(text[len("+приветствие"):]))
		xmppReply("✅ | Приветствие обновлено.")
		return

	case textLow == "кто я" || textLow == "кто ты" || strings.HasPrefix(textLow, "кто ты "):
		if textLow == "кто ты" {
			xmppReply("🤖 | Я — OpenIris, модератор-бот этой комнаты!")
			return
		}
		targetID := userID
		targetName := msg.Nick
		if strings.HasPrefix(textLow, "кто ты ") && len(parts) >= 3 {
			targetID, targetName, _ = xmppResolveUserID(chatID, parts[2])
		}
		data, err := loadProfileData(chatID, targetID)
		if err != nil {
			xmppReply("🤷‍♂️ | Участника нет в базе.")
			return
		}
		xmppReply(renderProfileText(chatID, profileTarget{id: targetID, name: targetName}, data))
		if chartPNG, err := generateActivityChart(targetID, chatID); err == nil && len(chartPNG) > 0 {
			if url, err := globalXMPPClient.UploadFile("activity.png", "image/png", chartPNG); err == nil && url != "" {
				_ = globalXMPPClient.SendRoomOOB(url)
			}
		}
		return

	case textLow == "ник" || strings.HasPrefix(textLow, "ник "):
		targetID := userID
		targetName := msg.Nick
		if len(parts) >= 2 {
			targetID, targetName, _ = xmppResolveUserID(chatID, parts[1])
		}
		xmppReply("🏷 Ник: " + getDisplayName(targetID, chatID, targetName))
		return

	case strings.HasPrefix(textLow, "+ник "):
		newNick := strings.TrimSpace(text[len("+ник"):])
		if newNick == "" {
			return
		}
		_, _ = db.Exec("UPDATE users SET nickname = ? WHERE user_id = ? AND chat_id = ?", newNick, userID, chatID)
		xmppReply(fmt.Sprintf("✅ | Ник изменён на %s", newNick))
		return

	case textLow == "описание" || strings.HasPrefix(textLow, "описание "):
		targetID := userID
		if len(parts) >= 2 {
			targetID, _, _ = xmppResolveUserID(chatID, parts[1])
		}
		var desc string
		_ = db.QueryRow("SELECT COALESCE(description,'') FROM users WHERE user_id = ? AND chat_id = ?", targetID, chatID).Scan(&desc)
		if desc == "" {
			xmppReply("📝 Описание не задано.")
		} else {
			xmppReply("📝 " + desc)
		}
		return

	case strings.HasPrefix(textLow, "+описание "):
		_, _ = db.Exec("UPDATE users SET description = ? WHERE user_id = ? AND chat_id = ?", strings.TrimSpace(text[len("+описание"):]), userID, chatID)
		xmppReply("✅ | Описание обновлено.")
		return

	case textLow == "кто админ":
		theme, _ := loadIrisTheme(db, chatID)
		rows, err := db.Query("SELECT COALESCE(NULLIF(nickname,''), NULLIF(first_name,''), username), rank FROM users WHERE chat_id = ? AND rank > 0 ORDER BY rank DESC", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name string
			var r int
			if rows.Scan(&name, &r) == nil {
				lines = append(lines, fmt.Sprintf("• %s — %s", name, theme.rankForms(r).I))
			}
		}
		if len(lines) == 0 {
			xmppReply("Администраторы в базе не назначены.")
		} else {
			xmppReply("🛡 Администрация:\n" + strings.Join(lines, "\n"))
		}
		return

	case textLow == "кто вип":
		rows, err := db.Query("SELECT COALESCE(NULLIF(nickname,''), NULLIF(first_name,''), username), COALESCE(vip_emoji,'💎') FROM users WHERE chat_id = ? AND is_vip = 1", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name, emoji string
			if rows.Scan(&name, &emoji) == nil {
				lines = append(lines, fmt.Sprintf("%s %s", emoji, name))
			}
		}
		if len(lines) == 0 {
			xmppReply("VIP-участников пока нет.")
		} else {
			xmppReply("💎 VIP-участники:\n" + strings.Join(lines, "\n"))
		}
		return

	case cmd == "вип":
		var isVIP bool
		var emoji string
		_ = db.QueryRow("SELECT COALESCE(is_vip,0), COALESCE(vip_emoji,'💎') FROM users WHERE user_id = ? AND chat_id = ?", userID, chatID).Scan(&isVIP, &emoji)
		if isVIP {
			xmppReply(fmt.Sprintf("%s | У тебя активен VIP-статус!", emoji))
		} else {
			xmppReply("У тебя нет VIP-статуса.")
		}
		return

	case (cmd == "+вип" || cmd == "-вип") && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[1])
		ensureUserRecord(targetID, chatID, targetName, targetName)
		val := 0
		if cmd == "+вип" {
			val = 1
		}
		_, _ = db.Exec("UPDATE users SET is_vip = ?, vip_granted_date = ? WHERE user_id = ? AND chat_id = ?", val, time.Now().Format("2006-01-02"), targetID, chatID)
		xmppReply(fmt.Sprintf("✅ | VIP %s для %s.", map[int]string{1: "выдан", 0: "снят"}[val], targetName))
		return

	case cmd == "+випэмодзи" && len(parts) >= 2:
		_, _ = db.Exec("UPDATE users SET vip_emoji = ? WHERE user_id = ? AND chat_id = ?", parts[1], userID, chatID)
		xmppReply("✅ | VIP-эмодзи обновлён: " + parts[1])
		return

	case (cmd == "+ранг" || cmd == "повысить") && len(parts) >= 3:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[1])
		newRank, err := strconv.Atoi(parts[2])
		if err != nil || newRank < 0 || newRank > 5 {
			xmppReply("ℹ️ | Формат: +ранг <ник> <0-5>")
			return
		}
		ensureUserRecord(targetID, chatID, targetName, targetName)
		_, _ = db.Exec("UPDATE users SET rank = ? WHERE user_id = ? AND chat_id = ?", newRank, targetID, chatID)
		xmppReply(fmt.Sprintf("✅ | Ранг %s изменён на %s (%d).", targetName, irisRankTitle(chatID, newRank), newRank))
		return

	case cmd == "+командарп" && len(parts) >= 3:
		trigger := strings.ToLower(parts[1])
		action := parts[2]
		emoji := "🎭"
		if len(parts) >= 4 {
			emoji = parts[3]
		}
		_, _ = db.Exec("INSERT INTO custom_rp (user_id, chat_id, trigger_name, action_text, emoji) VALUES (?, ?, ?, ?, ?)", userID, chatID, trigger, action, emoji)
		xmppReply(fmt.Sprintf("✅ | Добавлена RP-команда: %s %s <ник>", emoji, trigger))
		return

	case textLow == "мои рп":
		rows, err := db.Query("SELECT trigger_name, action_text, emoji FROM custom_rp WHERE chat_id = ? AND user_id = ?", chatID, userID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var t, a, e string
			if rows.Scan(&t, &a, &e) == nil {
				lines = append(lines, fmt.Sprintf("%s %s — %s", e, t, a))
			}
		}
		if len(lines) == 0 {
			xmppReply("У тебя пока нет своих RP-команд.")
		} else {
			xmppReply("🎭 Твои RP:\n" + strings.Join(lines, "\n"))
		}
		return

	case textLow == "кланы":
		rows, err := db.Query("SELECT name, (SELECT COUNT(*) FROM clan_members cm WHERE cm.clan_id = clans.id) FROM clans WHERE chat_id = ? ORDER BY id", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name string
			var cnt int
			if rows.Scan(&name, &cnt) == nil {
				lines = append(lines, fmt.Sprintf("🏰 %s (%d уч.)", name, cnt))
			}
		}
		if len(lines) == 0 {
			xmppReply("Кланов пока нет.")
		} else {
			xmppReply("Кланы:\n" + strings.Join(lines, "\n"))
		}
		return

	case textLow == "мой клан":
		var name, desc string
		err := db.QueryRow("SELECT c.name, COALESCE(c.description,'') FROM clan_members cm JOIN clans c ON cm.clan_id = c.id WHERE cm.user_id = ? AND c.chat_id = ?", userID, chatID).Scan(&name, &desc)
		if err != nil {
			xmppReply("Ты не состоишь в клане.")
		} else {
			xmppReply(fmt.Sprintf("🏰 Твой клан: %s\n%s", name, desc))
		}
		return

	case strings.HasPrefix(textLow, "создать клан "):
		name := strings.TrimSpace(text[len("создать клан"):])
		if name == "" {
			return
		}
		res, err := db.Exec("INSERT INTO clans (chat_id, owner_id, name, description, is_open) VALUES (?, ?, ?, '', 1)", chatID, userID, name)
		if err != nil {
			xmppReply("❌ | Не удалось создать клан.")
			return
		}
		clanID, _ := res.LastInsertId()
		_, _ = db.Exec("INSERT OR REPLACE INTO clan_members (clan_id, user_id) VALUES (?, ?)", clanID, userID)
		xmppReply(fmt.Sprintf("🏰 | Клан «%s» создан!", name))
		return

	case strings.HasPrefix(textLow, "+клан "):
		name := strings.TrimSpace(text[len("+клан"):])
		var clanID int64
		if err := db.QueryRow("SELECT id FROM clans WHERE chat_id = ? AND LOWER(name) = LOWER(?)", chatID, name).Scan(&clanID); err != nil {
			xmppReply("❌ | Клан не найден.")
			return
		}
		_, _ = db.Exec("INSERT OR REPLACE INTO clan_members (clan_id, user_id) VALUES (?, ?)", clanID, userID)
		xmppReply(fmt.Sprintf("✅ | Ты вступил в клан «%s».", name))
		return

	case textLow == "-клан" || textLow == "выйти из клана":
		_, _ = db.Exec("DELETE FROM clan_members WHERE user_id = ?", userID)
		xmppReply("✅ | Ты вышел из клана.")
		return

	case textLow == "удалить клан":
		var clanID int64
		if err := db.QueryRow("SELECT id FROM clans WHERE chat_id = ? AND owner_id = ?", chatID, userID).Scan(&clanID); err != nil {
			xmppReply("❌ | У тебя нет своего клана.")
			return
		}
		_, _ = db.Exec("DELETE FROM clan_members WHERE clan_id = ?", clanID)
		_, _ = db.Exec("DELETE FROM clans WHERE id = ?", clanID)
		xmppReply("🗑 | Клан удалён.")
		return

	case textLow == "участники клана":
		var clanID int64
		if err := db.QueryRow("SELECT clan_id FROM clan_members WHERE user_id = ?", userID).Scan(&clanID); err != nil {
			xmppReply("Ты не в клане.")
			return
		}
		rows, err := db.Query("SELECT COALESCE(NULLIF(u.nickname,''), NULLIF(u.first_name,''), u.username) FROM clan_members cm JOIN users u ON u.user_id = cm.user_id AND u.chat_id = ? WHERE cm.clan_id = ?", chatID, clanID)
		if err != nil {
			return
		}
		defer rows.Close()
		var members []string
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				members = append(members, "• "+n)
			}
		}
		xmppReply("👥 Участники клана:\n" + strings.Join(members, "\n"))
		return

	case textLow == "кружки":
		rows, err := db.Query("SELECT name, (SELECT COUNT(*) FROM club_members cm WHERE cm.club_id = clubs.id) FROM clubs WHERE chat_id = ?", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name string
			var cnt int
			if rows.Scan(&name, &cnt) == nil {
				lines = append(lines, fmt.Sprintf("🎯 %s (%d уч.)", name, cnt))
			}
		}
		if len(lines) == 0 {
			xmppReply("Кружков пока нет.")
		} else {
			xmppReply("Кружки:\n" + strings.Join(lines, "\n"))
		}
		return

	case strings.HasPrefix(textLow, "создать кружок "):
		name := strings.TrimSpace(text[len("создать кружок"):])
		if name == "" {
			return
		}
		res, err := db.Exec("INSERT INTO clubs (chat_id, owner_id, name, description) VALUES (?, ?, ?, '')", chatID, userID, name)
		if err != nil {
			xmppReply("❌ | Не удалось создать кружок.")
			return
		}
		clubID, _ := res.LastInsertId()
		_, _ = db.Exec("INSERT OR REPLACE INTO club_members (club_id, user_id) VALUES (?, ?)", clubID, userID)
		xmppReply(fmt.Sprintf("🎯 | Кружок «%s» создан!", name))
		return

	case strings.HasPrefix(textLow, "+кружок "):
		name := strings.TrimSpace(text[len("+кружок"):])
		var clubID int64
		if err := db.QueryRow("SELECT id FROM clubs WHERE chat_id = ? AND LOWER(name) = LOWER(?)", chatID, name).Scan(&clubID); err != nil {
			xmppReply("❌ | Кружок не найден.")
			return
		}
		_, _ = db.Exec("INSERT OR REPLACE INTO club_members (club_id, user_id) VALUES (?, ?)", clubID, userID)
		xmppReply(fmt.Sprintf("✅ | Ты вступил в кружок «%s».", name))
		return

	case strings.HasPrefix(textLow, "-кружок "):
		name := strings.TrimSpace(text[len("-кружок"):])
		var clubID int64
		if err := db.QueryRow("SELECT id FROM clubs WHERE chat_id = ? AND LOWER(name) = LOWER(?)", chatID, name).Scan(&clubID); err != nil {
			return
		}
		_, _ = db.Exec("DELETE FROM club_members WHERE club_id = ? AND user_id = ?", clubID, userID)
		xmppReply(fmt.Sprintf("✅ | Ты вышел из кружка «%s».", name))
		return

	case textLow == "ферма" || textLow == "фарма" || textLow == "ферама":
		var lastFarm string
		_ = db.QueryRow("SELECT COALESCE(last_farm_time,'') FROM users WHERE user_id = ? AND chat_id = ?", userID, chatID).Scan(&lastFarm)
		if lastFarm != "" {
			if t, err := time.Parse(time.RFC3339, lastFarm); err == nil && time.Since(t) < 4*time.Hour {
				rem := (4*time.Hour - time.Since(t)).Round(time.Minute)
				xmppReply(fmt.Sprintf("⏳ | %s, ферма будет доступна через %v", msg.Nick, rem))
				return
			}
		}
		reward := 50 + rand.Intn(101)
		result, err := db.Exec("UPDATE users SET balance = balance + ?, last_farm_time = ? WHERE user_id = ? AND chat_id = ? AND COALESCE(last_farm_time, '') = ? AND balance <= ?", reward, time.Now().Format(time.RFC3339Nano), userID, chatID, lastFarm, irisMaxBalance-int64(reward))
		if err := irisRequireAffected(result, err); err != nil {
			xmppReply("❌ | Урожай не начислен: ферма уже собрана, достигнут лимит баланса или БД недоступна.")
			return
		}
		xmppReply(fmt.Sprintf("🌾 | %s собрал урожай: +%d монет!", msg.Nick, reward))
		return

	case cmd == "+реп" || cmd == "-реп":
		if len(parts) < 2 {
			return
		}
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[1])
		if targetID == userID {
			xmppReply("❌ | Нельзя менять репутацию себе.")
			return
		}
		delta := 1
		verb := "повысил"
		if cmd == "-реп" {
			delta = -1
			verb = "понизил"
		}
		ensureUserRecord(targetID, chatID, targetName, targetName)
		_, _ = db.Exec("UPDATE users SET reputation = reputation + ? WHERE user_id = ? AND chat_id = ?", delta, targetID, chatID)
		xmppReply(fmt.Sprintf("⭐ | %s %s репутацию %s (%+d)", msg.Nick, verb, targetName, delta))
		return

	case textLow == "топ реп" || textLow == "рейтинг":
		rows, err := db.Query("SELECT COALESCE(NULLIF(nickname,''), NULLIF(first_name,''), username), reputation FROM users WHERE chat_id = ? ORDER BY reputation DESC LIMIT 10", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		pos := 1
		for rows.Next() {
			var name string
			var rep int
			if rows.Scan(&name, &rep) == nil {
				lines = append(lines, fmt.Sprintf("%d. %s — %d", pos, name, rep))
				pos++
			}
		}
		if len(lines) == 0 {
			xmppReply("Топ пуст.")
		} else {
			xmppReply("🏆 Топ репутации:\n" + strings.Join(lines, "\n"))
		}
		return

	case cmd == "брак" && len(parts) >= 2:
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[1])
		if targetID == userID {
			xmppReply("❌ | Нельзя вступить в брак с собой.")
			return
		}
		ensureUserRecord(targetID, chatID, targetName, targetName)
		if getSpouse(userID, chatID) != 0 || getSpouse(targetID, chatID) != 0 {
			xmppReply("💔 | Один из участников уже в браке.")
			return
		}
		_, _ = db.Exec("INSERT INTO marriages (chat_id, user1_id, user2_id, date) VALUES (?, ?, ?, ?)", chatID, userID, targetID, time.Now().Format("2006-01-02"))
		xmppReply(fmt.Sprintf("💍 | %s и %s теперь в браке!", msg.Nick, targetName))
		return

	case textLow == "развод":
		if getSpouse(userID, chatID) == 0 {
			xmppReply("❌ | Вы не в браке.")
			return
		}
		_, _ = db.Exec("DELETE FROM marriages WHERE chat_id = ? AND (user1_id = ? OR user2_id = ?)", chatID, userID, userID)
		xmppReply(fmt.Sprintf("💔 | %s развёлся.", msg.Nick))
		return

	case textLow == "браки":
		rows, err := db.Query("SELECT user1_id, user2_id, date FROM marriages WHERE chat_id = ?", chatID)
		if err != nil {
			return
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var u1, u2 int64
			var date string
			if rows.Scan(&u1, &u2, &date) == nil {
				n1 := getDisplayName(u1, chatID, strconv.FormatInt(u1, 10))
				n2 := getDisplayName(u2, chatID, strconv.FormatInt(u2, 10))
				lines = append(lines, fmt.Sprintf("💞 %s + %s (%s)", n1, n2, date))
			}
		}
		if len(lines) == 0 {
			xmppReply("Браков пока нет.")
		} else {
			xmppReply(strings.Join(lines, "\n"))
		}
		return

	case cmd == "подарить" && len(parts) >= 3:
		giftName := strings.ToLower(parts[1])
		gift, ok := gifts[giftName]
		if !ok {
			xmppReply("❌ | Неизвестный подарок.")
			return
		}
		var bal int
		_ = db.QueryRow("SELECT balance FROM users WHERE user_id = ? AND chat_id = ?", userID, chatID).Scan(&bal)
		if bal < gift.Price {
			xmppReply(fmt.Sprintf("💸 | Недостаточно монет (%d/%d).", bal, gift.Price))
			return
		}
		targetName := strings.Join(parts[2:], " ")
		result, err := db.Exec("UPDATE users SET balance = balance - ? WHERE user_id = ? AND chat_id = ? AND balance >= ?", gift.Price, userID, chatID, gift.Price)
		if err := irisRequireAffected(result, err); err != nil {
			xmppReply("❌ | Подарок не оплачен: баланс изменился или БД недоступна.")
			return
		}
		xmppReply(fmt.Sprintf("%s | %s подарил %s %s", gift.Emoji, msg.Nick, giftName, targetName))
		return

	case cmd == "кик" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetNick := parts[1]
		reason := strings.TrimSpace(strings.Join(parts[2:], " "))
		if err := globalXMPPClient.Kick(targetNick, reason); err != nil {
			xmppReply("❌ | Ошибка кика: " + err.Error())
			return
		}
		targetID, _, _ := xmppResolveUserID(chatID, targetNick)
		now := time.Now().Format(time.RFC3339)
		_, _ = db.Exec("INSERT INTO moderation_actions (chat_id, user_id, username, display_name, action_type, status, reason, admin_id, created_at, updated_at) VALUES (?, ?, ?, ?, 'kick', 'applied', ?, ?, ?, ?)",
			chatID, targetID, targetNick, targetNick, reason, userID, now, now)
		xmppReply(fmt.Sprintf("👢 | %s кикнут. %s", targetNick, reason))
		return

	case cmd == "бан" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		target := parts[1]
		reason := strings.TrimSpace(strings.Join(parts[2:], " "))
		targetID, targetName, targetJID := xmppResolveUserID(chatID, target)
		if targetJID == "" {
			xmppReply("❌ | Не удалось узнать JID пользователя " + targetName + " — укажите JID напрямую.")
			return
		}
		if err := globalXMPPClient.Ban(targetJID, reason); err != nil {
			xmppReply("❌ | Ошибка бана: " + err.Error())
			return
		}
		now := time.Now().Format(time.RFC3339)
		_, _ = db.Exec("INSERT INTO bans (chat_id, user_id, username, reason, admin_id, timestamp) VALUES (?, ?, ?, ?, ?, ?)",
			chatID, targetID, targetJID, reason, userID, now)
		_, _ = db.Exec("INSERT INTO moderation_actions (chat_id, user_id, username, display_name, action_type, status, reason, admin_id, created_at, updated_at) VALUES (?, ?, ?, ?, 'ban', 'active', ?, ?, ?, ?)",
			chatID, targetID, targetJID, targetName, reason, userID, now, now)
		xmppReply(fmt.Sprintf("🔨 | %s (%s) забанен. %s", targetName, targetJID, reason))
		return

	case cmd == "разбан" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		target := parts[1]
		_, _, targetJID := xmppResolveUserID(chatID, target)
		if targetJID == "" {
			targetJID = target
		}
		if err := globalXMPPClient.Unban(targetJID); err != nil {
			xmppReply("❌ | Ошибка разбана: " + err.Error())
			return
		}
		_, _ = db.Exec("DELETE FROM bans WHERE chat_id = ? AND username = ?", chatID, targetJID)
		_, _ = db.Exec("UPDATE moderation_actions SET status = 'revoked', updated_at = ? WHERE chat_id = ? AND username = ? AND action_type = 'ban' AND status = 'active'",
			time.Now().Format(time.RFC3339), chatID, targetJID)
		xmppReply(fmt.Sprintf("✅ | %s разбанен.", targetJID))
		return

	case cmd == "мут" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetNick := parts[1]
		reason := ""
		var dur time.Duration
		if len(parts) >= 3 {
			if d, ok := parseSimpleDuration(parts[2]); ok {
				dur = d
				reason = strings.TrimSpace(strings.Join(parts[3:], " "))
			} else {
				reason = strings.TrimSpace(strings.Join(parts[2:], " "))
			}
		}
		if err := globalXMPPClient.Mute(targetNick, reason); err != nil {
			xmppReply("❌ | Ошибка мута: " + err.Error())
			return
		}
		targetID, _, _ := xmppResolveUserID(chatID, targetNick)
		now := time.Now()
		until := ""
		if dur > 0 {
			until = now.Add(dur).Format(time.RFC3339)
			go func(nick string, d time.Duration) {
				time.Sleep(d)
				if globalXMPPClient != nil {
					_ = globalXMPPClient.Unmute(nick)
				}
			}(targetNick, dur)
		}
		_, _ = db.Exec("INSERT INTO moderation_actions (chat_id, user_id, username, display_name, action_type, status, reason, admin_id, created_at, updated_at, until_at) VALUES (?, ?, ?, ?, 'mute', 'active', ?, ?, ?, ?, ?)",
			chatID, targetID, targetNick, targetNick, reason, userID, now.Format(time.RFC3339), now.Format(time.RFC3339), until)
		xmppReply(fmt.Sprintf("🔇 | %s замучен. %s", targetNick, reason))
		return

	case cmd == "размут" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetNick := parts[1]
		if err := globalXMPPClient.Unmute(targetNick); err != nil {
			xmppReply("❌ | Ошибка размута: " + err.Error())
			return
		}
		_, _ = db.Exec("UPDATE moderation_actions SET status = 'revoked', updated_at = ? WHERE chat_id = ? AND username = ? AND action_type = 'mute' AND status = 'active'",
			time.Now().Format(time.RFC3339), chatID, targetNick)
		xmppReply(fmt.Sprintf("🔊 | %s размучен.", targetNick))
		return

	case cmd == "варн" && len(parts) >= 2:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetNick := parts[1]
		reason := strings.TrimSpace(strings.Join(parts[2:], " "))
		targetID, targetName, targetJID := xmppResolveUserID(chatID, targetNick)
		ensureUserRecord(targetID, chatID, targetName, targetName)
		_, _ = db.Exec("INSERT INTO warns (chat_id, user_id, admin_id, reason, expires_at) VALUES (?, ?, ?, ?, ?)",
			chatID, targetID, userID, reason, time.Now().Add(24*time.Hour).Format(time.RFC3339))
		var count int
		_ = db.QueryRow("SELECT COUNT(*) FROM warns WHERE chat_id = ? AND user_id = ?", chatID, targetID).Scan(&count)
		limit := getChatConfigSnapshot().WarnLimit
		if limit <= 0 {
			limit = 3
		}
		if count >= limit {
			action := strings.ToLower(getChatConfigSnapshot().WarnAction)
			if action == "ban" && targetJID != "" {
				_ = globalXMPPClient.Ban(targetJID, "превышен лимит варнов")
			} else if action == "kick" {
				_ = globalXMPPClient.Kick(targetNick, "превышен лимит варнов")
			} else {
				_ = globalXMPPClient.Mute(targetNick, "превышен лимит варнов")
			}
			_, _ = db.Exec("DELETE FROM warns WHERE chat_id = ? AND user_id = ?", chatID, targetID)
			xmppReply(fmt.Sprintf("⚠️ | %s получил варн (%d/%d) → применено %s!", targetNick, count, limit, action))
		} else {
			xmppReply(fmt.Sprintf("⚠️ | %s получил варн (%d/%d). %s", targetNick, count, limit, reason))
		}
		return

	case strings.HasPrefix(textLow, "снять варн ") && len(parts) >= 3:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[2])
		_, _ = db.Exec("DELETE FROM warns WHERE id = (SELECT id FROM warns WHERE chat_id = ? AND user_id = ? ORDER BY id DESC LIMIT 1)", chatID, targetID)
		xmppReply(fmt.Sprintf("✅ | Последний варн снят с %s.", targetName))
		return

	case strings.HasPrefix(textLow, "снять все варны ") && len(parts) >= 4:
		if !isAdmin {
			xmppReply("🚫 | Нет доступа.")
			return
		}
		targetID, targetName, _ := xmppResolveUserID(chatID, parts[3])
		_, _ = db.Exec("DELETE FROM warns WHERE chat_id = ? AND user_id = ?", chatID, targetID)
		xmppReply(fmt.Sprintf("✅ | Все варны сняты с %s.", targetName))
		return

	case textLow == "банлист":
		sendModList(chatID, "SELECT username, COALESCE(reason,'') FROM bans WHERE chat_id = ? ORDER BY id DESC LIMIT 15", "🔨 Банлист", "Банлист пуст.")
		return

	case textLow == "мутлист":
		sendModList(chatID, "SELECT COALESCE(NULLIF(display_name,''), username), COALESCE(reason,'') FROM moderation_actions WHERE chat_id = ? AND action_type = 'mute' AND status = 'active' ORDER BY id DESC LIMIT 15", "🔇 Мутлист", "Мутлист пуст.")
		return

	case textLow == "киклист":
		sendModList(chatID, "SELECT COALESCE(NULLIF(display_name,''), username), COALESCE(reason,'') FROM moderation_actions WHERE chat_id = ? AND action_type = 'kick' ORDER BY id DESC LIMIT 15", "👢 Киклист", "Киклист пуст.")
		return

	case textLow == "варнлист":
		sendModList(chatID, "SELECT COALESCE(NULLIF(u.nickname,''), NULLIF(u.first_name,''), u.username), COALESCE(w.reason,'') FROM warns w LEFT JOIN users u ON u.user_id = w.user_id AND u.chat_id = w.chat_id WHERE w.chat_id = ? ORDER BY w.id DESC LIMIT 15", "⚠️ Варнлист", "Варнлист пуст.")
		return
	}
	bridgeForwardXMPPToTG(msg)
}

func sendModList(chatID int64, query, title, emptyMsg string) {
	rows, err := db.Query(query, chatID)
	if err != nil {
		return
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var name, reason string
		if rows.Scan(&name, &reason) == nil {
			lines = append(lines, strings.TrimSpace(fmt.Sprintf("• %s %s", name, reason)))
		}
	}
	if len(lines) == 0 {
		xmppReply(emptyMsg)
	} else {
		xmppReply(title + ":\n" + strings.Join(lines, "\n"))
	}
}

func parseSimpleDuration(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, false
	}
	unit := time.Duration(0)
	numStr := ""
	switch {
	case strings.HasSuffix(s, "м"), strings.HasSuffix(s, "m"):
		unit = time.Minute
		numStr = s[:len(s)-len("m")]
		if strings.HasSuffix(s, "м") {
			numStr = strings.TrimSuffix(s, "м")
		}
	case strings.HasSuffix(s, "ч"), strings.HasSuffix(s, "h"):
		unit = time.Hour
		numStr = s[:len(s)-len("h")]
		if strings.HasSuffix(s, "ч") {
			numStr = strings.TrimSuffix(s, "ч")
		}
	case strings.HasSuffix(s, "д"), strings.HasSuffix(s, "d"):
		unit = 24 * time.Hour
		numStr = s[:len(s)-len("d")]
		if strings.HasSuffix(s, "д") {
			numStr = strings.TrimSuffix(s, "д")
		}
	default:
		return 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n <= 0 {
		return 0, false
	}
	return time.Duration(n) * unit, true
}
