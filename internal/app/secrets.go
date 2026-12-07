package app

import (
	"errors"
	"fmt"
	"strings"

	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secret"
	"github.com/macrat/agentic-andy/internal/store"
)

func validSecret(origin, name string) error {
	if o, err := scenario.OriginOf(origin); err != nil || o != origin {
		return fmt.Errorf("オリジン %q は https://example.com のような形で書いてください", origin)
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("秘密情報の名前が空です")
	}
	return nil
}

// SetSecret は秘密情報を保存する(新しく作るか、値を変える)。値は OS のキーチェーンにだけ置く。
func (a *App) SetSecret(origin, name, value string) error {
	if err := validSecret(origin, name); err != nil {
		return err
	}
	if value == "" {
		return errors.New("値が空です")
	}
	if err := a.keys.Set(secret.Account(origin, name), value); err != nil {
		return err
	}
	if err := a.db.AddSecretRef(store.SecretRef{Origin: origin, Name: name}); err != nil {
		return err
	}
	a.bus.Publish(TopicSettings, nil)
	return nil
}

// DeleteSecret は秘密情報を消す。キーチェーンから消せなければ一覧に残し、消し直せるようにする。
func (a *App) DeleteSecret(origin, name string) error {
	ref := store.SecretRef{Origin: origin, Name: name}
	if ok, err := a.db.HasSecretRef(ref); err != nil {
		return err
	} else if !ok {
		return store.ErrNotFound
	}
	if err := a.keys.Delete(secret.Account(origin, name)); err != nil {
		return err
	}
	if err := a.db.DeleteSecretRef(ref); err != nil {
		return err
	}
	a.bus.Publish(TopicSettings, nil)
	return nil
}

// RequestSecret は、利用者に秘密情報の入力を頼むカードをチャットに出す。
func (a *App) RequestSecret(origin, name, reason string) error {
	if err := validSecret(origin, name); err != nil {
		return err
	}
	r := &store.SecretRequest{ID: store.NewID("s"), Origin: origin, Name: name, Reason: reason}
	if err := a.db.CreateSecretRequest(r); err != nil {
		return err
	}
	return a.postCard(fmt.Sprintf("%s で使う「%s」を入力してください。", origin, name), store.CardSecret, r.ID)
}

// SubmitSecret は入力カードに入れた値を保存し、コーディネーターに知らせる(値は知らせない)。
func (a *App) SubmitSecret(requestID, value string) error {
	r, err := a.db.SecretRequest(requestID)
	if err != nil {
		return err
	}
	if value == "" {
		return errors.New("値が空です")
	}
	if ok, err := a.db.SetSecretRequestDone(requestID, true); err != nil {
		return err
	} else if !ok {
		return errors.New("この入力はもう済んでいます。値を変えるときは、設定の秘密情報から入れ直してください")
	}
	if err := a.SetSecret(r.Origin, r.Name, value); err != nil {
		if _, uerr := a.db.SetSecretRequestDone(requestID, false); uerr != nil {
			err = errors.Join(err, fmt.Errorf("入力の依頼を入力前に戻せません: %w", uerr))
		}
		return err
	}
	a.bus.Publish(TopicChat, nil)
	a.coord.wake(fmt.Sprintf("利用者が秘密情報 %s %s を入力しました。", r.Origin, r.Name))
	return nil
}

// Secrets は秘密情報のオリジンと名前の一覧。値は返さない。
func (a *App) Secrets() ([]store.SecretRef, error) { return a.db.Secrets() }

// HasSecret は秘密情報があるか。
func (a *App) HasSecret(origin, name string) (bool, error) {
	return a.db.HasSecretRef(store.SecretRef{Origin: origin, Name: name})
}

// SecretRequest はコーディネーターが頼んだ秘密情報の入力。
func (a *App) SecretRequest(id string) (*store.SecretRequest, error) { return a.db.SecretRequest(id) }
