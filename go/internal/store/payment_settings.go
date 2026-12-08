package store

// PaymentSettings holds the manual payment instructions shown on the payment
// page (single row, id = 1). Nothing here is charged automatically: the
// customer follows the link or transfers the money, then reports back to the
// admin, who grants tokens by hand.
type PaymentSettings struct {
	Enabled        bool
	PayeeName      string // who receives the bank transfer
	BankName       string
	AccountNumber  string
	TransferNote   string // memo the customer must copy into the transfer
	PayPalLink     string // payment page / PayPal.Me URL
	PayPalName     string // PayPal display name or handle
	MomoNumber     string
	MomoName       string
	UsdtNetwork    string // e.g. BEP20 (BSC)
	UsdtAddress    string
	UsdtName       string
	BinancePayUID  string // Binance Pay recipient UID
	BinancePayName string // Binance nickname shown next to the UID
	SupportContact string // where the customer reports the payment
	Instructions   string // free-form extra steps
}

func (db *DB) GetPaymentSettings() (PaymentSettings, bool, error) {
	row, err := db.QueryOne("SELECT * FROM payment_settings WHERE id = 1")
	if err != nil || row == nil {
		return PaymentSettings{}, false, err
	}
	return PaymentSettings{
		Enabled:        asInt(row["enabled"]) != 0,
		PayeeName:      asString(row["payee_name"]),
		BankName:       asString(row["bank_name"]),
		AccountNumber:  asString(row["account_number"]),
		TransferNote:   asString(row["transfer_note"]),
		PayPalLink:     asString(row["paypal_link"]),
		PayPalName:     asString(row["paypal_name"]),
		MomoNumber:     asString(row["momo_number"]),
		MomoName:       asString(row["momo_name"]),
		UsdtNetwork:    asString(row["usdt_network"]),
		UsdtAddress:    asString(row["usdt_address"]),
		UsdtName:       asString(row["usdt_name"]),
		BinancePayUID:  asString(row["binance_pay_uid"]),
		BinancePayName: asString(row["binance_pay_name"]),
		SupportContact: asString(row["support_contact"]),
		Instructions:   asString(row["instructions"]),
	}, true, nil
}

func (db *DB) SavePaymentSettings(settings PaymentSettings) error {
	enabled := 0
	if settings.Enabled {
		enabled = 1
	}
	_, err := db.Exec(
		"INSERT INTO payment_settings (id, enabled, payee_name, bank_name, account_number, transfer_note, "+
			"paypal_link, paypal_name, momo_number, momo_name, "+
			"usdt_network, usdt_address, usdt_name, "+
			"binance_pay_uid, binance_pay_name, support_contact, instructions, updated_at) "+
			"VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled, payee_name = excluded.payee_name, "+
			"bank_name = excluded.bank_name, account_number = excluded.account_number, "+
			"transfer_note = excluded.transfer_note, paypal_link = excluded.paypal_link, "+
			"paypal_name = excluded.paypal_name, momo_number = excluded.momo_number, "+
			"momo_name = excluded.momo_name, usdt_network = excluded.usdt_network, "+
			"usdt_address = excluded.usdt_address, usdt_name = excluded.usdt_name, "+
			"binance_pay_uid = excluded.binance_pay_uid, binance_pay_name = excluded.binance_pay_name, "+
			"support_contact = excluded.support_contact, instructions = excluded.instructions, "+
			"updated_at = excluded.updated_at",
		enabled, settings.PayeeName, settings.BankName, settings.AccountNumber, settings.TransferNote,
		settings.PayPalLink, settings.PayPalName, settings.MomoNumber, settings.MomoName,
		settings.UsdtNetwork, settings.UsdtAddress, settings.UsdtName,
		settings.BinancePayUID, settings.BinancePayName,
		settings.SupportContact, settings.Instructions, Now())
	return err
}
