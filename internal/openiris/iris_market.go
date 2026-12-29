package openiris

import (
	"database/sql"
	"errors"
	"time"
)

type irisOrder struct {
	ID, UserID, Price, Remaining int64
}

type irisOrderResult struct{ ID, Filled, Remaining, Cost int64 }

// Integer prices, escrow, resting-order price and price/time priority. Market
// orders are fill-or-kill: insufficient liquidity never leaves a partial trade.
func placeIrisOrder(database *sql.DB, chatID, userID int64, side string, quantity, price int64, market bool) (irisOrderResult, error) {
	result := irisOrderResult{}
	if (side != "buy" && side != "sell") || quantity < 1 || quantity > irisMaxAmount {
		return result, errors.New("некорректная заявка")
	}
	if !market {
		if _, err := irisNotional(quantity, price); err != nil {
			return result, err
		}
	}
	err := irisMoneyTx(database, func(tx *sql.Tx) error {
		if err := irisFinancialAccess(tx, chatID, userID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM iris_orders WHERE chat_id=? AND user_id=? AND status='open'`, chatID, userID).Scan(&count); err != nil {
			return err
		}
		if count >= 100 {
			return errors.New("максимум 100 открытых заявок")
		}
		other, order := "sell", "price ASC,id ASC"
		if side == "sell" {
			other, order = "buy", "price DESC,id ASC"
		}
		// order is chosen exclusively from the two constant strings above.
		rows, err := tx.Query(`SELECT id,user_id,price,remaining FROM iris_orders WHERE chat_id=? AND side=? AND status='open' AND user_id<>? AND NOT EXISTS (SELECT 1 FROM iris_safety_flags f WHERE f.chat_id=iris_orders.chat_id AND f.user_id=iris_orders.user_id AND f.kind='scam') ORDER BY `+order, chatID, other, userID)
		if err != nil {
			return err
		}
		var makers []irisOrder
		for rows.Next() {
			var maker irisOrder
			if err := rows.Scan(&maker.ID, &maker.UserID, &maker.Price, &maker.Remaining); err != nil {
				rows.Close()
				return err
			}
			makers = append(makers, maker)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		remaining, total := quantity, int64(0)
		var eligible []irisOrder
		for _, maker := range makers {
			if remaining == 0 {
				break
			}
			if !market && ((side == "buy" && maker.Price > price) || (side == "sell" && maker.Price < price)) {
				break
			}
			one, err := irisMayReceive(tx, chatID, userID, maker.UserID)
			if err != nil {
				return err
			}
			two, err := irisMayReceive(tx, chatID, maker.UserID, userID)
			if err != nil {
				return err
			}
			if !one || !two {
				continue
			}
			fill := min(remaining, maker.Remaining)
			cost, err := irisNotional(fill, maker.Price)
			if err != nil || cost > irisMaxAmount-total {
				return errors.New("общая стоимость сделки превышает 10¹²")
			}
			total += cost
			remaining -= fill
			eligible = append(eligible, maker)
		}
		if market && remaining > 0 {
			return errors.New("недостаточно встречных заявок: рыночная заявка отменена целиком")
		}
		orderPrice := price
		if market {
			// Fully filled immediately; price is only metadata, not a future limit.
			orderPrice = eligible[0].Price
		}
		insert, err := tx.Exec(`INSERT INTO iris_orders(chat_id,user_id,side,price,quantity,remaining,status,created_at) VALUES (?,?,?,?,?,?,'open',?)`, chatID, userID, side, orderPrice, quantity, quantity, time.Now().Unix())
		if err != nil {
			return err
		}
		result.ID, err = insert.LastInsertId()
		if err != nil {
			return err
		}
		asset, reserve := "gold", quantity
		if side == "buy" {
			asset = "coins"
			reserve = total
			if !market {
				reserve, _ = irisNotional(quantity, price)
			}
		}
		if err := irisAssetChange(tx, chatID, userID, asset, -reserve, "order_reserve", result.ID); err != nil {
			return err
		}
		remaining = quantity
		for _, maker := range eligible {
			fill := min(remaining, maker.Remaining)
			cost, _ := irisNotional(fill, maker.Price)
			buyer, seller, buyID, sellID := userID, maker.UserID, result.ID, maker.ID
			if side == "sell" {
				buyer, seller, buyID, sellID = maker.UserID, userID, maker.ID, result.ID
			}
			if err := irisAssetChange(tx, chatID, buyer, "gold", fill, "trade", sellID); err != nil {
				return err
			}
			if err := irisAssetChange(tx, chatID, seller, "coins", cost, "trade", buyID); err != nil {
				return err
			}
			if side == "buy" && !market && price > maker.Price {
				if err := irisAssetChange(tx, chatID, userID, "coins", fill*(price-maker.Price), "price_refund", result.ID); err != nil {
					return err
				}
			}
			left := maker.Remaining - fill
			status := "open"
			if left == 0 {
				status = "filled"
			}
			if _, err := tx.Exec(`UPDATE iris_orders SET remaining=?,status=? WHERE id=?`, left, status, maker.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO iris_trades(chat_id,buyer_id,seller_id,buy_order_id,sell_order_id,quantity,price,created_at) VALUES (?,?,?,?,?,?,?,?)`, chatID, buyer, seller, buyID, sellID, fill, maker.Price, time.Now().Unix()); err != nil {
				return err
			}
			remaining -= fill
		}
		status := "open"
		if remaining == 0 {
			status = "filled"
		}
		if _, err := tx.Exec(`UPDATE iris_orders SET remaining=?,status=? WHERE id=?`, remaining, status, result.ID); err != nil {
			return err
		}
		result.Filled, result.Remaining, result.Cost = quantity-remaining, remaining, total
		return nil
	})
	if err != nil {
		return irisOrderResult{}, err
	}
	return result, nil
}

func cancelIrisOrder(database *sql.DB, chatID, userID, orderID int64) error {
	return irisMoneyTx(database, func(tx *sql.Tx) error {
		var side string
		var price, remaining int64
		if err := tx.QueryRow(`SELECT side,price,remaining FROM iris_orders WHERE id=? AND chat_id=? AND user_id=? AND status='open'`, orderID, chatID, userID).Scan(&side, &price, &remaining); err != nil {
			return errors.New("своя открытая заявка не найдена")
		}
		asset, refund := "gold", remaining
		if side == "buy" {
			asset, refund = "coins", remaining*price
		}
		if err := irisAssetChange(tx, chatID, userID, asset, refund, "order_cancel", orderID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE iris_orders SET status='cancelled' WHERE id=?`, orderID)
		return err
	})
}
