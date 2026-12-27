package evm

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"

	"lux.network/crypto/evm"
)

var (
	errInvalidRLP = errors.New("evm: invalid RLP encoding")
	errBadSig     = errors.New("evm: invalid transaction signature")
	secp256k1N    = evm.S256().Params().N
	secp256k1Half = new(big.Int).Rsh(secp256k1N, 1)
)

// Sender recovers the EIP-155 legacy or EIP-1559 dynamic-fee sender address
// from a signed transaction.
func Sender(signer evm.Signer, tx *evm.Transaction) (evm.Address, error) {
	if tx == nil || signer == nil {
		return evm.Address{}, errBadSig
	}
	v, r, s := tx.RawSignatureValues()
	if v == nil || r == nil || s == nil {
		return evm.Address{}, errBadSig
	}
	if !validLowSSig(r, s) {
		return evm.Address{}, errBadSig
	}

	var (
		recID byte
		hash  evm.Hash
	)
	switch tx.Type() {
	case evm.LegacyTxType:
		if v.IsUint64() && (v.Uint64() == 27 || v.Uint64() == 28) {
			recID = byte(v.Uint64() - 27)
			hash = evm.NewEIP155Signer(nil).Hash(tx)
		} else {
			if v.Cmp(big.NewInt(35)) < 0 {
				return evm.Address{}, errBadSig
			}
			cid := tx.ChainId()
			if cid == nil || signer.ChainID() == nil || cid.Cmp(signer.ChainID()) != 0 {
				return evm.Address{}, fmt.Errorf("evm: invalid chain id %v for signer %v", cid, signer.ChainID())
			}
			vSub := new(big.Int).Sub(v, big.NewInt(35))
			vSub.Sub(vSub, new(big.Int).Lsh(cid, 1))
			if !vSub.IsUint64() || vSub.Uint64() > 1 {
				return evm.Address{}, errBadSig
			}
			recID = byte(vSub.Uint64())
			hash = signer.Hash(tx)
		}
	case evm.DynamicFeeTxType:
		cid := tx.ChainId()
		if cid == nil || signer.ChainID() == nil || cid.Cmp(signer.ChainID()) != 0 {
			return evm.Address{}, fmt.Errorf("evm: invalid chain id %v for signer %v", cid, signer.ChainID())
		}
		if !v.IsUint64() || v.Uint64() > 1 {
			return evm.Address{}, errBadSig
		}
		recID = byte(v.Uint64())
		hash = signer.Hash(tx)
	default:
		return evm.Address{}, fmt.Errorf("evm: unsupported transaction type %d", tx.Type())
	}

	var sig [evm.SignatureLength]byte
	r.FillBytes(sig[0:32])
	s.FillBytes(sig[32:64])
	sig[64] = recID
	pub, err := evm.SigToPub(hash[:], sig[:])
	if err != nil {
		return evm.Address{}, err
	}
	return evm.PubkeyToAddress(*pub), nil
}

// UnmarshalBinary decodes a legacy (EIP-155) or EIP-1559 (0x02) binary
// transaction produced by Transaction.MarshalBinary.
func UnmarshalBinary(raw []byte) (*evm.Transaction, error) {
	if len(raw) == 0 {
		return nil, errors.New("evm: empty transaction bytes")
	}
	if raw[0] == evm.DynamicFeeTxType {
		items, rest, err := decodeRLPList(raw[1:])
		if err != nil || len(rest) != 0 || len(items) != 12 {
			return nil, fmt.Errorf("evm: invalid type-2 transaction: %w", errInvalidRLP)
		}
		chainID, err := items[0].bigInt()
		if err != nil {
			return nil, err
		}
		nonce, err := items[1].uint64()
		if err != nil {
			return nil, err
		}
		tip, err := items[2].bigInt()
		if err != nil {
			return nil, err
		}
		feeCap, err := items[3].bigInt()
		if err != nil {
			return nil, err
		}
		gas, err := items[4].uint64()
		if err != nil {
			return nil, err
		}
		to, err := items[5].optAddr()
		if err != nil {
			return nil, err
		}
		value, err := items[6].bigInt()
		if err != nil {
			return nil, err
		}
		data, err := items[7].bytes()
		if err != nil {
			return nil, err
		}
		al, err := items[8].accessList()
		if err != nil {
			return nil, err
		}
		v, err := items[9].bigInt()
		if err != nil {
			return nil, err
		}
		r, err := items[10].bigInt()
		if err != nil {
			return nil, err
		}
		s, err := items[11].bigInt()
		if err != nil {
			return nil, err
		}
		return evm.NewTx(&evm.DynamicFeeTx{
			ChainID:    chainID,
			Nonce:      nonce,
			GasTipCap:  tip,
			GasFeeCap:  feeCap,
			Gas:        gas,
			To:         to,
			Value:      value,
			Data:       data,
			AccessList: al,
			V:          v,
			R:          r,
			S:          s,
		}), nil
	}

	items, rest, err := decodeRLPList(raw)
	if err != nil || len(rest) != 0 || len(items) != 9 {
		return nil, fmt.Errorf("evm: invalid legacy transaction: %w", errInvalidRLP)
	}
	nonce, err := items[0].uint64()
	if err != nil {
		return nil, err
	}
	gasPrice, err := items[1].bigInt()
	if err != nil {
		return nil, err
	}
	gas, err := items[2].uint64()
	if err != nil {
		return nil, err
	}
	to, err := items[3].optAddr()
	if err != nil {
		return nil, err
	}
	value, err := items[4].bigInt()
	if err != nil {
		return nil, err
	}
	data, err := items[5].bytes()
	if err != nil {
		return nil, err
	}
	v, err := items[6].bigInt()
	if err != nil {
		return nil, err
	}
	r, err := items[7].bigInt()
	if err != nil {
		return nil, err
	}
	s, err := items[8].bigInt()
	if err != nil {
		return nil, err
	}
	return evm.NewTx(&evm.LegacyTx{
		Nonce:    nonce,
		GasPrice: gasPrice,
		Gas:      gas,
		To:       to,
		Value:    value,
		Data:     data,
		V:        v,
		R:        r,
		S:        s,
	}), nil
}

func validLowSSig(r, s *big.Int) bool {
	if r.Sign() <= 0 || s.Sign() <= 0 {
		return false
	}
	if r.Cmp(secp256k1N) >= 0 || s.Cmp(secp256k1Half) > 0 {
		return false
	}
	return true
}

type rlpItem struct {
	isList bool
	raw    []byte
	items  []rlpItem
}

func (it rlpItem) bytes() ([]byte, error) {
	if it.isList {
		return nil, errInvalidRLP
	}
	return bytes.Clone(it.raw), nil
}

func (it rlpItem) bigInt() (*big.Int, error) {
	b, err := it.bytes()
	if err != nil {
		return nil, err
	}
	if len(b) > 0 && b[0] == 0 {
		return nil, errInvalidRLP
	}
	return new(big.Int).SetBytes(b), nil
}

func (it rlpItem) uint64() (uint64, error) {
	v, err := it.bigInt()
	if err != nil || !v.IsUint64() {
		return 0, errInvalidRLP
	}
	return v.Uint64(), nil
}

func (it rlpItem) optAddr() (*evm.Address, error) {
	b, err := it.bytes()
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) != evm.AddressLength {
		return nil, errInvalidRLP
	}
	var a evm.Address
	copy(a[:], b)
	return &a, nil
}

func (it rlpItem) accessList() ([]evm.AccessTuple, error) {
	if !it.isList {
		return nil, errInvalidRLP
	}
	if len(it.items) == 0 {
		return nil, nil
	}
	out := make([]evm.AccessTuple, len(it.items))
	for i, entry := range it.items {
		if !entry.isList || len(entry.items) != 2 {
			return nil, errInvalidRLP
		}
		addrB, err := entry.items[0].bytes()
		if err != nil || len(addrB) != evm.AddressLength {
			return nil, errInvalidRLP
		}
		var addr evm.Address
		copy(addr[:], addrB)
		if !entry.items[1].isList {
			return nil, errInvalidRLP
		}
		keys := make([]evm.Hash, len(entry.items[1].items))
		for j, k := range entry.items[1].items {
			kb, err := k.bytes()
			if err != nil || len(kb) != evm.HashLength {
				return nil, errInvalidRLP
			}
			copy(keys[j][:], kb)
		}
		out[i] = evm.AccessTuple{Address: addr, StorageKeys: keys}
	}
	return out, nil
}

func decodeRLPList(src []byte) ([]rlpItem, []byte, error) {
	it, rest, err := decodeRLP(src)
	if err != nil || !it.isList {
		return nil, nil, errInvalidRLP
	}
	return it.items, rest, nil
}

func decodeRLP(src []byte) (rlpItem, []byte, error) {
	if len(src) == 0 {
		return rlpItem{}, nil, errInvalidRLP
	}
	b := src[0]
	switch {
	case b < 0x80:
		return rlpItem{raw: src[:1]}, src[1:], nil
	case b <= 0xb7:
		n := int(b - 0x80)
		if len(src) < 1+n {
			return rlpItem{}, nil, errInvalidRLP
		}
		payload := src[1 : 1+n]
		if n == 1 && payload[0] < 0x80 {
			return rlpItem{}, nil, errInvalidRLP
		}
		return rlpItem{raw: payload}, src[1+n:], nil
	case b <= 0xbf:
		lenSize := int(b - 0xb7)
		if len(src) < 1+lenSize || src[1] == 0 {
			return rlpItem{}, nil, errInvalidRLP
		}
		n, ok := readLen(src[1 : 1+lenSize])
		if !ok || n < 56 || len(src)-1-lenSize < n {
			return rlpItem{}, nil, errInvalidRLP
		}
		return rlpItem{raw: src[1+lenSize : 1+lenSize+n]}, src[1+lenSize+n:], nil
	case b <= 0xf7:
		n := int(b - 0xc0)
		if len(src) < 1+n {
			return rlpItem{}, nil, errInvalidRLP
		}
		items, err := decodeSeq(src[1 : 1+n])
		if err != nil {
			return rlpItem{}, nil, err
		}
		return rlpItem{isList: true, items: items}, src[1+n:], nil
	default:
		lenSize := int(b - 0xf7)
		if len(src) < 1+lenSize || src[1] == 0 {
			return rlpItem{}, nil, errInvalidRLP
		}
		n, ok := readLen(src[1 : 1+lenSize])
		if !ok || n < 56 || len(src)-1-lenSize < n {
			return rlpItem{}, nil, errInvalidRLP
		}
		items, err := decodeSeq(src[1+lenSize : 1+lenSize+n])
		if err != nil {
			return rlpItem{}, nil, err
		}
		return rlpItem{isList: true, items: items}, src[1+lenSize+n:], nil
	}
}

func decodeSeq(src []byte) ([]rlpItem, error) {
	var out []rlpItem
	for len(src) > 0 {
		it, rest, err := decodeRLP(src)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
		src = rest
	}
	return out, nil
}

func readLen(b []byte) (int, bool) {
	if len(b) > 8 {
		return 0, false
	}
	var n uint64
	for _, c := range b {
		n = (n << 8) | uint64(c)
	}
	const maxInt = uint64(^uint(0) >> 1)
	if n > maxInt {
		return 0, false
	}
	return int(n), true
}
