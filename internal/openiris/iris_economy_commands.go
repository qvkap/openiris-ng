package openiris

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/fogleman/gg"
	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

func irisEconomyChat(msg *telego.Message) int64 {
	if msg.Chat.Type == telego.ChatTypePrivate {
		return allowedChatID
	}
	return msg.Chat.ID
}

func irisEconomyTarget(msg *telego.Message, arguments []string) int64 {
	if len(arguments) == 1 {
		return resolveUser(irisEconomyChat(msg), arguments[0])
	}
	if len(arguments) == 0 && msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && !msg.ReplyToMessage.From.IsBot {
		return msg.ReplyToMessage.From.ID
	}
	return 0
}

func irisValidateFinancialTarget(bot *telego.Bot, chatID, userID int64) error {
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(chatID), UserID: userID})
	if err != nil || member == nil || member.MemberUser().ID != userID || member.MemberUser().IsBot {
		return errors.New("не удалось подтвердить получателя: нужен участник этого чата, не бот")
	}
	switch member.MemberStatus() {
	case telego.MemberStatusMember, telego.MemberStatusAdministrator, telego.MemberStatusCreator:
		return nil
	case telego.MemberStatusRestricted:
		if restricted, ok := member.(*telego.ChatMemberRestricted); ok && restricted.IsMember {
			return nil
		}
	}
	return errors.New("получатель не участник настроенного чата")
}

// Only financial commands and help are routed from private chats. Membership and command
// permissions are always checked against the one configured community.
func handleIrisPrivateEconomy(bot *telego.Bot, msg *telego.Message) bool {
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	text := normalizeIrisCommand(msg.Text, username)
	key := irisExtensionKey(text)
	if firstField(text) == "помощь" {
		key = "help"
	}
	if key != "help" && key != "wallet" && key != "transfers" && key != "checks" && key != "exchange" && key != "gold_issue" {
		return false
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(allowedChatID), UserID: msg.From.ID})
	if err != nil || member == nil || member.MemberUser().ID != msg.From.ID || member.MemberUser().IsBot || (member.MemberStatus() != telego.MemberStatusMember && member.MemberStatus() != telego.MemberStatusAdministrator && member.MemberStatus() != telego.MemberStatusCreator && member.MemberStatus() != telego.MemberStatusRestricted) {
		sendMsgPlain(bot, msg.Chat.ID, "❌ Доступно только участникам настроенного чата; не удалось подтвердить участие.")
		return true
	}
	if restricted, ok := member.(*telego.ChatMemberRestricted); ok && !restricted.IsMember {
		sendMsgPlain(bot, msg.Chat.ID, "❌ Вы не участник настроенного чата.")
		return true
	}
	if !canUserAccessCommand(allowedChatID, msg.From.ID, key, bot) {
		sendMsgPlain(bot, msg.Chat.ID, "🚫 Нет доступа к команде.")
		return true
	}
	msg = irisNormalizedMessage(msg, text)
	if key == "help" {
		handleHelp(bot, msg)
		return true
	} else if key == "exchange" || key == "gold_issue" {
		err = handleIrisExchange(bot, msg, text, key)
	} else {
		err = handleIrisEconomy(bot, msg, text, key)
	}
	if err != nil {
		sendMsgPlain(bot, msg.Chat.ID, "❌ "+err.Error())
	}
	return true
}

func handleIrisEconomy(bot *telego.Bot, msg *telego.Message, text, key string) error {
	chatID := irisEconomyChat(msg)
	line, _, _ := strings.Cut(text, "\n")
	low := strings.ToLower(line)
	parts := strings.Fields(line)
	if key == "wallet" {
		if low == "мешок" || low == "баланс" {
			var coins, gold, reservedCoins, reservedGold, checks int64
			err := db.QueryRow(`SELECT COALESCE(balance,0) FROM users WHERE chat_id=? AND user_id=?`, chatID, msg.From.ID).Scan(&coins)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			err = db.QueryRow(`SELECT gold FROM iris_assets WHERE chat_id=? AND user_id=?`, chatID, msg.From.ID).Scan(&gold)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := db.QueryRow(`SELECT COALESCE(SUM(CASE WHEN side='buy' THEN remaining*price ELSE 0 END),0),COALESCE(SUM(CASE WHEN side='sell' THEN remaining ELSE 0 END),0) FROM iris_orders WHERE chat_id=? AND user_id=? AND status='open'`, chatID, msg.From.ID).Scan(&reservedCoins, &reservedGold); err != nil {
				return err
			}
			if err := db.QueryRow(`SELECT COALESCE(SUM(amount),0) FROM iris_checks WHERE chat_id=? AND sender_id=? AND status='pending'`, chatID, msg.From.ID).Scan(&checks); err != nil {
				return err
			}
			sendMsg(bot, msg.Chat.ID, fmt.Sprintf("💰 <b>Локальный мешок OpenIris</b>\nМонеты: %d\nГолд: %d\nВ заявках: %d монет / %d голд\nВ чеках: %d монет\n\nВиртуальные средства этого чата, не валюта Iris. Покупки и вывода за реальные деньги нет. Монеты зарабатываются командой «ферма».", coins, gold, reservedCoins, reservedGold, checks))
			return nil
		}
		rows, err := db.Query(`SELECT asset,delta,reason,reference_id,created_at FROM iris_ledger WHERE chat_id=? AND user_id=? ORDER BY id DESC LIMIT 20`, chatID, msg.From.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "📜 <b>Последние локальные операции OpenIris</b>\n(старые ферма/подарки/панель в этот журнал не входят)"
		for rows.Next() {
			var asset, reason string
			var delta, reference, created int64
			if err := rows.Scan(&asset, &delta, &reason, &reference, &created); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%s %+d %s — %s #%d", time.Unix(created, 0).In(irisTimezone).Format("02.01 15:04"), delta, html.EscapeString(asset), html.EscapeString(reason), reference)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		sendMsg(bot, msg.Chat.ID, out)
		return nil
	}
	if key == "transfers" {
		if irisStarts(low, "разрешить переводы", "запретить переводы") {
			if len(parts) < 2 {
				return errors.New("разрешить/запретить переводы {всем|@user}")
			}
			arguments := parts[2:]
			targetID := irisEconomyTarget(msg, arguments)
			all := len(arguments) == 1 && strings.EqualFold(arguments[0], "всем")
			if !all && targetID <= 0 {
				return errors.New("укажите отправителя или «всем»")
			}
			if all {
				targetID = 0
			}
			err := irisMoneyTx(db, func(tx *sql.Tx) error {
				if all {
					if _, err := tx.Exec(`DELETE FROM iris_transfer_rules WHERE chat_id=? AND recipient_id=?`, chatID, msg.From.ID); err != nil {
						return err
					}
				}
				_, err := tx.Exec(`INSERT INTO iris_transfer_rules VALUES (?,?,?,?) ON CONFLICT(chat_id,recipient_id,sender_id) DO UPDATE SET allowed=excluded.allowed`, chatID, msg.From.ID, targetID, strings.HasPrefix(low, "разрешить"))
				return err
			})
			if err == nil {
				sendMsgPlain(bot, msg.Chat.ID, "✅ Правила входящих переводов обновлены (также применяются к чекам и подбору сделок).")
			}
			return err
		}
		if len(parts) < 2 {
			return errors.New("передать {сумма} [голд] {@user|ID}, либо ответом")
		}
		amount, err := irisAmount(parts[1])
		if err != nil {
			return err
		}
		asset, args := "coins", parts[2:]
		if len(args) > 0 && strings.EqualFold(args[0], "голд") {
			asset, args = "gold", args[1:]
		}
		targetID := irisEconomyTarget(msg, args)
		if targetID <= 0 {
			return errors.New("не найден получатель; укажите ID или известный @username")
		}
		if err := irisValidateFinancialTarget(bot, chatID, targetID); err != nil {
			return err
		}
		if err := transferIrisMoney(db, chatID, msg.From.ID, targetID, amount, asset); err != nil {
			return err
		}
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("✅ Переведено %d %s пользователю %d. Без комиссии; локальная валюта OpenIris.", amount, asset, targetID))
		return nil
	}
	if irisStarts(low, "создать чек", "+чек", "+именной чек") {
		// Bearer codes must never be published into a group or debug log.
		if msg.Chat.Type != telego.ChatTypePrivate {
			return errors.New("создавайте и активируйте чеки в личных сообщениях бота; сначала напишите ему /start")
		}
		offset := 1
		if strings.EqualFold(parts[0], "создать") || strings.EqualFold(parts[0], "+именной") {
			offset = 2
		}
		if len(parts) <= offset {
			return errors.New("создать чек {сумма}; +именной чек {сумма} {@user|ID}")
		}
		amount, err := irisAmount(parts[offset])
		if err != nil {
			return err
		}
		named := strings.EqualFold(parts[0], "+именной")
		var recipient int64
		if named {
			recipient = irisEconomyTarget(msg, parts[offset+1:])
			if recipient <= 0 {
				return errors.New("не найден получатель именного чека")
			}
			if err := irisValidateFinancialTarget(bot, chatID, recipient); err != nil {
				return err
			}
		} else if len(parts) != offset+1 {
			return errors.New("создать чек {сумма}")
		}
		id, code, err := createIrisCheck(db, chatID, msg.From.ID, recipient, amount)
		if err != nil {
			return err
		}
		_, err = bot.SendMessage(tu.Message(tu.ID(msg.Chat.ID), fmt.Sprintf("🧾 Локальный чек №%d на %d монет OpenIris. Получатель: %d (0 — любой, кроме автора).\nКод — секрет, передайте только получателю:\n<code>%s</code>\nАктивация в ЛС: активировать чек {код}\nОтмена: отменить чек %d", id, amount, recipient, code, id)).WithParseMode(telego.ModeHTML))
		if err != nil {
			if refundErr := finishIrisCheck(db, chatID, msg.From.ID, strconv.FormatInt(id, 10), true); refundErr != nil {
				return fmt.Errorf("доставка кода и автоматическая отмена не подтверждены; проверьте чек %d и при необходимости отмените вручную: %w", id, refundErr)
			}
			return errors.New("не удалось доставить код; чек отменён и сумма возвращена")
		}
		return nil
	}
	if irisStarts(low, "активировать чек", "отменить чек", "удалить чек", "-чек") {
		cancel := !strings.HasPrefix(low, "активировать")
		if !cancel && msg.Chat.Type != telego.ChatTypePrivate {
			return errors.New("активируйте чек в ЛС бота, чтобы не раскрывать код")
		}
		offset := 2
		if strings.HasPrefix(low, "-чек") {
			offset = 1
		}
		if len(parts) != offset+1 {
			return errors.New("укажите один код (для активации) или номер/код (для отмены)")
		}
		if err := finishIrisCheck(db, chatID, msg.From.ID, parts[offset], cancel); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ Чек обработан, баланс обновлён.")
		return nil
	}
	var rows *sql.Rows
	var err error
	if irisStarts(low, "мои чеки") {
		page := 1
		if len(parts) == 3 {
			n, parseErr := strconv.Atoi(parts[2])
			if parseErr != nil || n < 1 || n > 1000000 {
				return errors.New("номер страницы: 1…1000000")
			}
			page = n
		} else if len(parts) != 2 {
			return errors.New("мои чеки [страница]")
		}
		rows, err = db.Query(`SELECT id,amount,recipient_id,status FROM iris_checks WHERE chat_id=? AND sender_id=? ORDER BY id DESC LIMIT 20 OFFSET ?`, chatID, msg.From.ID, (page-1)*20)
	} else if len(parts) == 2 && strings.EqualFold(parts[0], "чек") {
		rows, err = db.Query(`SELECT id,amount,recipient_id,status FROM iris_checks WHERE chat_id=? AND (sender_id=? OR recipient_id=?) AND (CAST(id AS TEXT)=? OR code_hash=?)`, chatID, msg.From.ID, msg.From.ID, parts[1], irisCheckHash(parts[1]))
	} else {
		return errors.New("мои чеки; чек {номер}; создать чек {сумма} в ЛС")
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	out := "🧾 <b>Локальные чеки OpenIris</b> (секретные коды повторно не показываются)"
	for rows.Next() {
		var id, amount, recipient int64
		var status string
		if err := rows.Scan(&id, &amount, &recipient, &status); err != nil {
			return err
		}
		out += fmt.Sprintf("\n#%d — %d монет, получатель %d: %s", id, amount, recipient, html.EscapeString(status))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sendMsg(bot, msg.Chat.ID, out)
	return nil
}

func handleIrisExchange(bot *telego.Bot, msg *telego.Message, text, key string) error {
	chatID := irisEconomyChat(msg)
	parts := strings.Fields(text)
	low := strings.ToLower(text)
	if key == "gold_issue" {
		if getUserRank(msg.From.ID, chatID, bot) < 5 {
			return errors.New("выпуск локального голда требует 5 ранга независимо от ДК")
		}
		if len(parts) < 3 {
			return errors.New("биржа выпуск {количество} {@user|ID}, либо ответом")
		}
		amount, err := irisAmount(parts[2])
		if err != nil {
			return err
		}
		target := irisEconomyTarget(msg, parts[3:])
		if target <= 0 {
			return errors.New("укажите получателя локального голда")
		}
		if err := irisValidateFinancialTarget(bot, chatID, target); err != nil {
			return err
		}
		err = irisMoneyTx(db, func(tx *sql.Tx) error {
			if err := irisFinancialAccess(tx, chatID, target); err != nil {
				return err
			}
			return irisAssetChange(tx, chatID, target, "gold", amount, "gold_issue", msg.From.ID)
		})
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("✅ Выпущено %d виртуального голда OpenIris для %d; автор выпуска %d записан в журнале. Не валюта оригинального Iris.", amount, target, msg.From.ID))
		}
		return err
	}
	if irisStarts(low, "биржа отменить") {
		if len(parts) != 3 {
			return errors.New("биржа отменить {номер своей заявки}")
		}
		id, err := irisAmount(parts[2])
		if err != nil {
			return err
		}
		if err := cancelIrisOrder(db, chatID, msg.From.ID, id); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ Заявка отменена, неисполненный резерв возвращён.")
		return nil
	}
	if irisStarts(low, "биржа купить", "биржа продать") {
		side := "buy"
		if strings.EqualFold(parts[1], "продать") {
			side = "sell"
		}
		market := len(parts) >= 4 && strings.EqualFold(parts[2], "по") && strings.EqualFold(parts[3], "рынку")
		var quantity, price int64
		var err error
		if market && len(parts) == 5 {
			quantity, err = irisAmount(parts[4])
		} else if !market && len(parts) == 4 {
			quantity, err = irisAmount(parts[2])
			if err == nil {
				price, err = irisAmount(parts[3])
			}
		} else {
			return errors.New("биржа купить/продать {количество} {цена}; биржа купить/продать по рынку {количество}")
		}
		if err != nil {
			return err
		}
		result, err := placeIrisOrder(db, chatID, msg.From.ID, side, quantity, price, market)
		if err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("📈 Локальная заявка #%d: исполнено %d голд за %d монет, в стакане осталось %d. Самосделки исключены.", result.ID, result.Filled, result.Cost, result.Remaining))
		return nil
	}
	if irisStarts(low, "биржа график") {
		days := 7
		if len(parts) == 3 {
			n, err := strconv.Atoi(parts[2])
			if err != nil || n < 1 || n > 365 {
				return errors.New("период графика: 1…365 дней")
			}
			days = n
		} else if len(parts) != 2 {
			return errors.New("биржа график [число дней]")
		}
		return sendIrisMarketChart(bot, msg, days)
	}
	if low == "биржа клава" {
		_, err := bot.SendMessage(tu.Message(tu.ID(msg.Chat.ID), "📈 Локальная биржа OpenIris. Форматы: биржа купить/продать {количество} {цена}; биржа отменить {номер}.").WithReplyMarkup(tu.Keyboard(tu.KeyboardRow(tu.KeyboardButton("Биржа"), tu.KeyboardButton("Биржа мои заявки")), tu.KeyboardRow(tu.KeyboardButton("Мешок"), tu.KeyboardButton("Биржа график"))).WithResizeKeyboard()))
		return err
	}
	var rows *sql.Rows
	var err error
	if irisStarts(low, "биржа мои заявки") {
		page := 1
		if len(parts) == 4 {
			n, parseErr := strconv.Atoi(parts[3])
			if parseErr != nil || n < 1 || n > 1000000 {
				return errors.New("номер страницы: 1…1000000")
			}
			page = n
		} else if len(parts) != 3 {
			return errors.New("биржа мои заявки [страница]")
		}
		rows, err = db.Query(`SELECT id,user_id,side,price,remaining FROM iris_orders WHERE chat_id=? AND user_id=? AND status='open' ORDER BY id DESC LIMIT 30 OFFSET ?`, chatID, msg.From.ID, (page-1)*30)
	} else if low == "биржа" {
		rows, err = db.Query(`SELECT id,user_id,side,price,remaining FROM (SELECT id,user_id,side,price,remaining FROM iris_orders WHERE chat_id=? AND status='open' AND side='sell' ORDER BY price,id LIMIT 10) UNION ALL SELECT id,user_id,side,price,remaining FROM (SELECT id,user_id,side,price,remaining FROM iris_orders WHERE chat_id=? AND status='open' AND side='buy' ORDER BY price DESC,id LIMIT 10)`, chatID, chatID)
	} else {
		return errors.New("биржа; биржа мои заявки; биржа купить/продать {количество} {цена}; биржа отменить {номер}; биржа график")
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	out := "📈 <b>Локальная биржа OpenIris</b>\nГолд ↔ монеты (целая цена, без комиссий и реальных денег).\nВыпуск голда: только ранг 5, «биржа выпуск {количество} {ID}»."
	for rows.Next() {
		var id, userID, price, remaining int64
		var side string
		if err := rows.Scan(&id, &userID, &side, &price, &remaining); err != nil {
			return err
		}
		out += fmt.Sprintf("\n#%d %s %d × %d; автор %d", id, side, remaining, price, userID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sendMsg(bot, msg.Chat.ID, out)
	return nil
}

func sendIrisMarketChart(bot *telego.Bot, msg *telego.Message, days int) error {
	rows, err := db.Query(`SELECT strftime('%Y-%m-%d',created_at,'unixepoch','+3 hours'),SUM(quantity*price*1.0)/SUM(quantity*1.0) FROM iris_trades WHERE chat_id=? AND created_at>=? GROUP BY 1 ORDER BY 1`, irisEconomyChat(msg), time.Now().AddDate(0, 0, -days).Unix())
	if err != nil {
		return err
	}
	var dates []string
	var prices []float64
	for rows.Next() {
		var date string
		var price float64
		if err := rows.Scan(&date, &price); err != nil {
			rows.Close()
			return err
		}
		dates = append(dates, date)
		prices = append(prices, price)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(prices) == 0 {
		return errors.New("за этот период ещё не было локальных сделок")
	}
	select {
	case imgGenChan <- struct{}{}:
		defer func() { <-imgGenChan }()
	default:
		return errors.New("генератор графиков занят, попробуйте позже")
	}
	palette := irisChartColors(irisEconomyChat(msg))
	regular, bold, err := quoteFontFaces(14)
	if err != nil {
		return err
	}
	defer regular.Close()
	defer bold.Close()
	dc := gg.NewContext(760, 420)
	dc.SetFontFace(bold)
	dc.SetHexColor(palette.Background)
	dc.Clear()
	dc.SetHexColor(palette.Text)
	dc.DrawStringAnchored("OpenIris local gold / coins - daily VWAP", 380, 30, 0.5, 0.5)
	dc.SetFontFace(regular)
	maxPrice := prices[0]
	for _, price := range prices {
		maxPrice = max(maxPrice, price)
	}
	dc.SetLineWidth(2)
	dc.DrawLine(70, 60, 70, 350)
	dc.DrawLine(70, 350, 710, 350)
	dc.Stroke()
	dc.DrawStringAnchored(fmt.Sprintf("%.2f", maxPrice), 35, 70, 0.5, 0.5)
	dc.DrawStringAnchored(dates[0], 110, 385, 0.5, 0.5)
	dc.DrawStringAnchored(dates[len(dates)-1], 650, 385, 0.5, 0.5)
	dc.SetHexColor(palette.Accent)
	for i, price := range prices {
		x := 70 + float64(i)*640/float64(max(1, len(prices)-1))
		y := 350 - price/maxPrice*270
		if i == 0 {
			dc.MoveTo(x, y)
		} else {
			dc.LineTo(x, y)
		}
	}
	dc.Stroke()
	for i, price := range prices {
		dc.DrawCircle(70+float64(i)*640/float64(max(1, len(prices)-1)), 350-price/maxPrice*270, 3)
		dc.Fill()
	}
	var png bytes.Buffer
	if err := dc.EncodePNG(&png); err != nil {
		return err
	}
	_, err = bot.SendPhoto(&telego.SendPhotoParams{ChatID: tu.ID(msg.Chat.ID), Photo: tu.File(namedReader{Reader: bytes.NewReader(png.Bytes()), name: "openiris-market.png"}), Caption: fmt.Sprintf("Локальная биржа OpenIris — средневзвешенная цена по дням (МСК), последние %d дней. Дни без сделок пропущены.", days)})
	return err
}
