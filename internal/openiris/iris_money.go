package openiris

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const irisMaxAmount int64 = 1_000_000_000_000
const irisMaxBalance int64 = 1_000_000_000_000_000

var irisEconomySchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_economy_lock (id INTEGER PRIMARY KEY CHECK(id=1))`,
	`INSERT OR IGNORE INTO iris_economy_lock VALUES (1)`,
	`CREATE TABLE IF NOT EXISTS iris_assets (chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, gold INTEGER NOT NULL DEFAULT 0 CHECK(typeof(gold)='integer' AND gold>=0), PRIMARY KEY(chat_id,user_id))`,
	`CREATE TABLE IF NOT EXISTS iris_ledger (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, asset TEXT NOT NULL, delta INTEGER NOT NULL, reason TEXT NOT NULL, reference_id INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS iris_ledger_user ON iris_ledger(chat_id,user_id,id)`,
	`CREATE TABLE IF NOT EXISTS iris_transfer_rules (chat_id INTEGER NOT NULL, recipient_id INTEGER NOT NULL, sender_id INTEGER NOT NULL, allowed INTEGER NOT NULL, PRIMARY KEY(chat_id,recipient_id,sender_id))`,
	`CREATE TABLE IF NOT EXISTS iris_checks (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, sender_id INTEGER NOT NULL, recipient_id INTEGER NOT NULL DEFAULT 0, amount INTEGER NOT NULL CHECK(amount>0), code_hash TEXT NOT NULL UNIQUE, status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','claimed','cancelled')), claimed_by INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS iris_orders (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, side TEXT NOT NULL CHECK(side IN ('buy','sell')), price INTEGER NOT NULL CHECK(price>0), quantity INTEGER NOT NULL CHECK(quantity>0), remaining INTEGER NOT NULL CHECK(remaining>=0 AND remaining<=quantity), status TEXT NOT NULL CHECK(status IN ('open','filled','cancelled')), created_at INTEGER NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS iris_orders_book ON iris_orders(chat_id,status,side,price,id)`,
	`CREATE TABLE IF NOT EXISTS iris_trades (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, buyer_id INTEGER NOT NULL, seller_id INTEGER NOT NULL, buy_order_id INTEGER NOT NULL, sell_order_id INTEGER NOT NULL, quantity INTEGER NOT NULL CHECK(quantity>0), price INTEGER NOT NULL CHECK(price>0), created_at INTEGER NOT NULL)`,
}

func irisAmount(input string) (int64, error) {
	if input == "" || strings.Trim(input, "0123456789") != "" {
		return 0, errors.New("сумма должна быть положительным целым числом")
	}
	n, err := strconv.ParseInt(input, 10, 64)
	if err != nil || n < 1 || n > irisMaxAmount {
		return 0, fmt.Errorf("допустимая сумма: 1…%d", irisMaxAmount)
	}
	return n, nil
}

func irisNotional(quantity, price int64) (int64, error) {
	if quantity < 1 || price < 1 || quantity > irisMaxAmount/price {
		return 0, errors.New("некорректный объём: количество × цена должно быть от 1 до 10¹²")
	}
	return quantity * price, nil
}

// Acquire SQLite's writer lock before reading balances or policy. No network
// calls occur inside these transactions. Other processes use the same lock.
func irisMoneyTx(database *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := database.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE iris_economy_lock SET id=id WHERE id=1`); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func irisFinancialAccess(tx *sql.Tx, chatID, userID int64) error {
	if userID <= 0 {
		return errors.New("некорректный пользователь")
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM iris_safety_flags WHERE chat_id=? AND user_id=? AND kind='scam'`, chatID, userID).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("финансовые операции ID %d ограничены локальной SCAM-отметкой; отмена своих чеков/заявок остаётся доступной", userID)
	}
	return nil
}

func irisMayReceive(tx *sql.Tx, chatID, senderID, recipientID int64) (bool, error) {
	var allowed bool
	err := tx.QueryRow(`SELECT allowed FROM iris_transfer_rules WHERE chat_id=? AND recipient_id=? AND sender_id IN (0,?) ORDER BY sender_id DESC LIMIT 1`, chatID, recipientID, senderID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return allowed, err
}

func irisAssetChange(tx *sql.Tx, chatID, userID int64, asset string, delta int64, reason string, ref int64) error {
	if userID <= 0 || delta > irisMaxBalance || delta < -irisMaxBalance {
		return errors.New("некорректное изменение баланса")
	}
	var result sql.Result
	var err error
	switch asset {
	case "coins":
		if _, err := tx.Exec(`INSERT OR IGNORE INTO users(user_id,chat_id) VALUES (?,?)`, userID, chatID); err != nil {
			return err
		}
		result, err = tx.Exec(`UPDATE users SET balance=COALESCE(balance,0)+? WHERE chat_id=? AND user_id=? AND typeof(COALESCE(balance,0))='integer' AND COALESCE(balance,0)+? BETWEEN 0 AND ?`, delta, chatID, userID, delta, irisMaxBalance)
	case "gold":
		if _, err := tx.Exec(`INSERT OR IGNORE INTO iris_assets(chat_id,user_id) VALUES (?,?)`, chatID, userID); err != nil {
			return err
		}
		result, err = tx.Exec(`UPDATE iris_assets SET gold=gold+? WHERE chat_id=? AND user_id=? AND gold+? BETWEEN 0 AND ?`, delta, chatID, userID, delta, irisMaxBalance)
	default:
		return errors.New("неизвестная валюта")
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("недостаточно средств или превышен максимальный баланс")
	}
	_, err = tx.Exec(`INSERT INTO iris_ledger(chat_id,user_id,asset,delta,reason,reference_id,created_at) VALUES (?,?,?,?,?,?,?)`, chatID, userID, asset, delta, reason, ref, time.Now().Unix())
	return err
}

func transferIrisMoney(database *sql.DB, chatID, senderID, recipientID, amount int64, asset string) error {
	if senderID == recipientID || amount < 1 || amount > irisMaxAmount {
		return errors.New("нельзя переводить себе; сумма должна быть от 1 до 10¹²")
	}
	return irisMoneyTx(database, func(tx *sql.Tx) error {
		for _, id := range []int64{senderID, recipientID} {
			if err := irisFinancialAccess(tx, chatID, id); err != nil {
				return err
			}
		}
		allowed, err := irisMayReceive(tx, chatID, senderID, recipientID)
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("получатель запретил переводы")
		}
		if err := irisAssetChange(tx, chatID, senderID, asset, -amount, "transfer", recipientID); err != nil {
			return err
		}
		return irisAssetChange(tx, chatID, recipientID, asset, amount, "transfer", senderID)
	})
}

func irisCheckHash(code string) string {
	hash := sha256.Sum256([]byte(code))
	return hex.EncodeToString(hash[:])
}

func createIrisCheck(database *sql.DB, chatID, senderID, recipientID, amount int64) (int64, string, error) {
	if amount < 1 || amount > irisMaxAmount || recipientID < 0 || recipientID == senderID {
		return 0, "", errors.New("некорректная сумма или получатель чека")
	}
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return 0, "", err
	}
	code := hex.EncodeToString(token[:])
	var id int64
	err := irisMoneyTx(database, func(tx *sql.Tx) error {
		if err := irisFinancialAccess(tx, chatID, senderID); err != nil {
			return err
		}
		if recipientID != 0 {
			if err := irisFinancialAccess(tx, chatID, recipientID); err != nil {
				return err
			}
		}
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM iris_checks WHERE chat_id=? AND sender_id=? AND status='pending'`, chatID, senderID).Scan(&count); err != nil {
			return err
		}
		if count >= 100 {
			return errors.New("максимум 100 неактивированных чеков")
		}
		result, err := tx.Exec(`INSERT INTO iris_checks(chat_id,sender_id,recipient_id,amount,code_hash,created_at) VALUES (?,?,?,?,?,?)`, chatID, senderID, recipientID, amount, irisCheckHash(code), time.Now().Unix())
		if err != nil {
			return err
		}
		id, err = result.LastInsertId()
		if err != nil {
			return err
		}
		return irisAssetChange(tx, chatID, senderID, "coins", -amount, "check_reserve", id)
	})
	if err != nil {
		return 0, "", err
	}
	return id, code, nil
}

func finishIrisCheck(database *sql.DB, chatID, userID int64, reference string, cancel bool) error {
	return irisMoneyTx(database, func(tx *sql.Tx) error {
		var id, senderID, recipientID, amount int64
		var status string
		err := tx.QueryRow(`SELECT id,sender_id,recipient_id,amount,status FROM iris_checks WHERE chat_id=? AND (code_hash=? OR CAST(id AS TEXT)=?)`, chatID, irisCheckHash(reference), reference).Scan(&id, &senderID, &recipientID, &amount, &status)
		if err != nil || status != "pending" {
			return errors.New("активный чек не найден")
		}
		destination, nextStatus := userID, "claimed"
		if cancel {
			if senderID != userID {
				return errors.New("можно отменять только свои чеки")
			}
			nextStatus = "cancelled"
		} else {
			// IDs are public metadata; redemption always requires the bearer code.
			if len(reference) != 48 || userID == senderID || (recipientID != 0 && recipientID != userID) {
				return errors.New("для активации нужен код и соответствующий получатель")
			}
			for _, uid := range []int64{senderID, userID} {
				if err := irisFinancialAccess(tx, chatID, uid); err != nil {
					return err
				}
			}
			allowed, err := irisMayReceive(tx, chatID, senderID, userID)
			if err != nil {
				return err
			}
			if !allowed {
				return errors.New("переводы от отправителя запрещены получателем")
			}
		}
		if err := irisAssetChange(tx, chatID, destination, "coins", amount, "check_"+nextStatus, id); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE iris_checks SET status=?,claimed_by=? WHERE id=? AND status='pending'`, nextStatus, userID, id)
		return err
	})
}
