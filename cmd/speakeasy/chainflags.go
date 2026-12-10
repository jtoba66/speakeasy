package main

import (
	"errors"
	"flag"
	"os"
	"strings"

	"github.com/gnolang/gno/gno.land/pkg/gnoclient"
	"github.com/gnolang/gno/tm2/pkg/crypto/keys"

	"github.com/speakeasy-gno/speakeasy/internal/chain"
	"github.com/speakeasy-gno/speakeasy/internal/wallet"
	"github.com/speakeasy-gno/speakeasy/internal/zk"
)

// chainFlags are shared by every command that talks to a node.
type chainFlags struct {
	rpc, chainID, pool, gasFee string
	gasWanted                  int64
	keys, wallet               string
	// signing: a gnokey keybase entry, or a mnemonic from an env var
	home, key, mnemonicEnv string
	// tor is auto, on or off (see tornet.go); server marks commands run by
	// operators (relayer, web server, deploy), whose traffic needs no Tor.
	tor    string
	server bool
}

func (c *chainFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.rpc, "remote", "http://127.0.0.1:26657", "node RPC address; a comma-separated list fails over in order")
	fs.StringVar(&c.chainID, "chainid", "dev", "chain ID")
	fs.StringVar(&c.pool, "pool", chain.DefaultPool, "pool realm path")
	fs.StringVar(&c.gasFee, "gas-fee", "auto", "fee per transaction, or auto to price from the chain's gas price")
	fs.Int64Var(&c.gasWanted, "gas-wanted", 0, "gas limit per transaction (0: simulate)")
	fs.StringVar(&c.keys, "keys", defaultKeys(), "directory with proving keys (default: $SPEAKEASY_KEYS, else the ceremony keys)")
	fs.StringVar(&c.wallet, "wallet", wallet.DefaultPath(), "note wallet file")
	fs.StringVar(&c.home, "home", "", "gnokey home directory (with -key)")
	fs.StringVar(&c.key, "key", "", "gnokey key name or address; password from SPEAKEASY_KEY_PASSWORD")
	fs.StringVar(&c.mnemonicEnv, "mnemonic-env", "SPEAKEASY_MNEMONIC", "env var holding a BIP39 mnemonic (used when -key is empty)")
	fs.StringVar(&c.tor, "tor", envOr("SPEAKEASY_TOR", "auto"), "hide your IP with Tor: auto (when talking to a non-local node or relayer), on, or off")
	// Applied as soon as it is parsed, before any connection (also set by
	// SPEAKEASY_PROXY in main).
	fs.Func("proxy", "send node, relayer and association-set traffic through a proxy, e.g. socks5://127.0.0.1:9050 for Tor", chain.UseProxy)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (c *chainFlags) cfg() chain.Config {
	return chain.Config{RPC: c.rpc, ChainID: c.chainID, Pool: c.pool, GasFee: c.gasFee, GasWanted: c.gasWanted}
}

func (c *chainFlags) signer() (gnoclient.Signer, error) {
	if c.key != "" {
		kb, err := keys.NewKeyBaseFromDir(c.home)
		if err != nil {
			return nil, err
		}
		return &gnoclient.SignerFromKeybase{Keybase: kb, Account: c.key, Password: os.Getenv("SPEAKEASY_KEY_PASSWORD"), ChainID: c.chainID}, nil
	}
	m := strings.TrimSpace(os.Getenv(c.mnemonicEnv))
	if m == "" {
		return nil, errors.New("no signing key: pass -key, or set " + c.mnemonicEnv)
	}
	return gnoclient.SignerFromBip39(m, c.chainID, "", 0, 0)
}

// dial connects, with a signer when withSigner is set.
func (c *chainFlags) dial(withSigner bool) (*chain.Client, error) {
	if err := c.network(false); err != nil {
		return nil, err
	}
	var s gnoclient.Signer
	if withSigner {
		var err error
		if s, err = c.signer(); err != nil {
			return nil, err
		}
	}
	return chain.Dial(c.cfg(), s)
}

// loadKeys loads a circuit's keys and refuses ones that do not match the
// deployed pool.
func (c *chainFlags) loadKeys(cl *chain.Client, name string) (*zk.Keys, error) {
	k, err := zk.Load(c.keys, name)
	if err != nil {
		return nil, err
	}
	if cl != nil {
		if err := cl.CheckVK(name, zk.VKDigest(k.VK)); err != nil {
			return nil, err
		}
	}
	return k, nil
}

// openWallet opens the note wallet with a leaf cache for this pool.
func (c *chainFlags) openWallet(cl *chain.Client) (*wallet.Wallet, error) {
	w, err := wallet.Open(c.wallet)
	if err != nil {
		return nil, err
	}
	if cl != nil {
		cl.SetLeafCache(wallet.FileLeafCache{Path: wallet.LeafCachePath(c.wallet, c.chainID, c.pool)})
	}
	return w, nil
}

// ceremonyKeys holds the keys from the multi-party setup ceremony, the ones
// the committed vk.gno files were written from.
const ceremonyKeys = "keys/ceremony"

// defaultKeys is the proving key directory: $SPEAKEASY_KEYS when set (CI
// and local test chains use throwaway keys from speakeasy setup), else the
// ceremony keys.
func defaultKeys() string {
	if k := os.Getenv("SPEAKEASY_KEYS"); k != "" {
		return k
	}
	return ceremonyKeys
}
