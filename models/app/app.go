package app

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/orm"
)

func init() { orm.Register[App]("app") }

type App struct {
	mixin.Model[App]

	Name string `json:"name"`

	SecretKey []byte `json:"-"`
}

func New(db *datastore.Datastore) *App {
	a := new(App)
	a.Init(db)
	return a
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("app")
}
