package vault

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/consensys/gnark-crypto/ecc/bn254/fr"

	"github.com/speakeasy-gno/speakeasy/internal/shielded"
)

// An audit turns a viewing key's view of the vault into transactions.
// Vault transaction t owns nullifiers 2t, 2t+1 and outputs 2t, 2t+1, so
// the key holder sees what the account spent and received in each one.
// It cannot see the other side of a payment, or tell a withdrawal from a
// merge. Times are not on chain; the app adds them from its history.

// AuditTx is one vault transaction that touched the account.
type AuditTx struct {
	Seq     int      `json:"seq"`  // vault transaction number, from 1
	Kind    string   `json:"kind"` // deposit, received, sent, withdrawn (withdrawal or merge)
	In      uint64   `json:"in_ugnot"`
	Out     uint64   `json:"out_ugnot"`
	Net     int64    `json:"net_ugnot"`
	Pending bool     `json:"pending,omitempty"` // its outputs await insertion
	Origin  string   `json:"origin,omitempty"`  // depositor of the deposit this value traces to
	Notes   []string `json:"notes,omitempty"`   // commitments the account received
	Spent   []string `json:"spent,omitempty"`   // commitments the account spent
}

// Audit is an account's full report.
type Audit struct {
	Address  string    `json:"address"`
	Unit     string    `json:"unit,omitempty"`     // GNOT (default) or the token's symbol
	Decimals int       `json:"decimals,omitempty"` // of the unit; 0 means GNOT's 6
	Balance  uint64    `json:"balance_ugnot"`
	Incoming uint64    `json:"incoming_ugnot"`
	TotalIn  uint64    `json:"total_in_ugnot"`
	TotalOut uint64    `json:"total_out_ugnot"`
	Txs      []AuditTx `json:"transactions"`
}

// Deposit records which address made the deposit with a given label (the
// vault's public Deposits log).
type DepositRecord struct {
	Label     string // hex
	Depositor string
	Amount    uint64
}

// BuildAudit scans the vault with v and groups the account's notes by
// transaction. deps, when given, names the depositor behind each label.
func BuildAudit(c Chain, v shielded.Viewer, address string, deps []DepositRecord) (*Audit, error) {
	t, err := c.SyncTree()
	if err != nil {
		return nil, err
	}
	outs, err := c.Outputs(0)
	if err != nil {
		return nil, err
	}
	nulls, err := c.Nullifiers(0)
	if err != nil {
		return nil, err
	}
	nullPos := make(map[fr.Element]int, len(nulls))
	for i, n := range nulls {
		if _, dup := nullPos[n]; !dup {
			nullPos[n] = i
		}
	}
	origin := map[string]string{}
	for _, d := range deps {
		origin[d.Label] = d.Depositor
	}

	type txAcc struct {
		mine  int // outputs of this tx the account can decrypt
		in    uint64
		out   uint64
		notes []string
		spent []string
		label string
		pend  bool
	}
	txs := map[int]*txAcc{}
	get := func(i int) *txAcc {
		if txs[i] == nil {
			txs[i] = &txAcc{}
		}
		return txs[i]
	}
	a := &Audit{Address: address}
	for i, o := range outs {
		idx := uint64(i)
		if idx < t.NextIndex() && t.Leaf(idx) != o.Commitment {
			return nil, fmt.Errorf("vault: outputs log and tree disagree at %d", i)
		}
		n, ok := v.Decrypt(o.Cipher, o.Commitment)
		if !ok {
			continue
		}
		tx := get(i / 2)
		tx.mine++
		cm := o.Commitment.Bytes()
		l := n.Label.Bytes()
		if tx.label == "" || n.Amount > 0 {
			tx.label = fmt.Sprintf("%x", l)
		}
		if n.Amount == 0 {
			continue
		}
		tx.in += n.Amount
		tx.notes = append(tx.notes, fmt.Sprintf("%x", cm))
		if idx >= t.NextIndex() {
			tx.pend = true
			a.Incoming += n.Amount
			continue
		}
		if p, spent := nullPos[v.Nullifier(o.Commitment, idx)]; spent {
			sp := get(p / 2)
			sp.out += n.Amount
			sp.spent = append(sp.spent, fmt.Sprintf("%x", cm))
		} else {
			a.Balance += n.Amount
		}
	}
	for i := 0; i <= len(nulls)/2+len(outs)/2; i++ {
		tx := txs[i]
		if tx == nil || (tx.in == 0 && tx.out == 0) {
			continue
		}
		at := AuditTx{Seq: i + 1, In: tx.in, Out: tx.out, Net: int64(tx.in) - int64(tx.out), Pending: tx.pend, Notes: tx.notes, Spent: tx.spent}
		switch {
		case tx.out == 0 && tx.mine == 2:
			at.Kind = "deposit"
		case tx.out == 0:
			at.Kind = "received"
		case tx.mine == 1:
			at.Kind = "sent"
		default:
			at.Kind = "withdrawn" // both outputs ours (or none, a drain): a withdrawal or a merge
		}
		if tx.out == 0 {
			at.Origin = origin[tx.label]
		}
		a.TotalIn += tx.in
		a.TotalOut += tx.out
		a.Txs = append(a.Txs, at)
	}
	return a, nil
}

// KindLabel is the plain-English name of an audit transaction kind.
func KindLabel(kind string) string {
	switch kind {
	case "deposit":
		return "Deposit"
	case "received":
		return "Received"
	case "sent":
		return "Sent"
	case "withdrawn":
		return "Withdrawn or merged"
	}
	return kind
}

// WriteCSV writes the report as CSV, amounts as decimals in the report's
// unit (GNOT unless Unit says otherwise).
func (a *Audit) WriteCSV(w io.Writer) error {
	unit, dec := "gnot", 6
	if a.Unit != "" && a.Unit != "GNOT" {
		unit, dec = strings.ToLower(a.Unit), a.Decimals
	}
	gnot := func(u int64) string { return decimal(u, dec) }
	cw := csv.NewWriter(w)
	cw.Write([]string{"seq", "type", "received_" + unit, "spent_" + unit, "net_" + unit, "status", "origin_depositor", "notes_received", "notes_spent"})
	for _, t := range a.Txs {
		status := "settled"
		if t.Pending {
			status = "awaiting insertion"
		}
		cw.Write([]string{strconv.Itoa(t.Seq), KindLabel(t.Kind), gnot(int64(t.In)), gnot(int64(t.Out)), gnot(t.Net), status, t.Origin, join(t.Notes), join(t.Spent)})
	}
	cw.Flush()
	return cw.Error()
}

// decimal formats base units with dec decimals ("-1.500000" for -1500000, 6).
func decimal(u int64, dec int) string {
	sign := ""
	if u < 0 {
		sign, u = "-", -u
	}
	scale := int64(1)
	for i := 0; i < dec; i++ {
		scale *= 10
	}
	if dec == 0 {
		return fmt.Sprintf("%s%d", sign, u)
	}
	return fmt.Sprintf("%s%d.%0*d", sign, u/scale, dec, u%scale)
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}
