package a

import "b"

var _ b.Owner = (*User)(nil)

type User struct {
	name string
	Age  int
	Base
}

type Base struct{}

func (Base) Email() string { return "" }

func (u *User) GetName() string { return u.name } // want `method User.GetName has a Get prefix: rename it with rename_method {"type_name":"User","method_name":"GetName","new_method_name":"Name","package_path":"a"}`

func (User) GetPair() (int, error) { return 0, nil } // want `User.GetPair`

// The interface in b is where the rename starts.
func (u *User) GetOwner() string { return "" }

// The new name is taken by a field, a promoted method, a method.
func (u User) GetAge() int      { return u.Age }
func (u User) GetEmail() string { return "" }
func (u User) GetID() int       { return 0 }
func (u User) ID() int          { return 0 }

// The new name would implement fmt.Stringer or error.
func (u User) GetString() string { return "" }
func (u User) GetError() string  { return "" }

func (u User) GetByID(id int) User { return u }
func (u User) GetReady()           {}
func (u User) Get() User           { return u }
func (u User) Getter() User        { return u }
func (u User) Get2() User          { return u }
func (u User) getRole() string     { return "" }

func GetUser() User { return User{} }

func (u User) GetKept() int { return 0 } //nolint:getterprefix // API

type Box[T any] struct{ v T }

func (b *Box[T]) GetValue() T { return b.v } // want `method Box.GetValue has a Get prefix: rename it to Value$`

type Source[T any] interface {
	GetItem() T // want `method Source.GetItem has a Get prefix: rename it to Item$`
}

type Store interface {
	b.Owner
	GetSize() int // want `"type_name":"Store","method_name":"GetSize"`
	GetLen() int
	Len() int
	GetKey(k string) string
}

type store struct{ b.Owner }

// Renamed together with Store.GetSize.
func (store) GetSize() int           { return 0 }
func (store) GetLen() int            { return 0 }
func (store) Len() int               { return 0 }
func (store) GetKey(k string) string { return k }

func local() {
	type inner interface{ GetX() int }
}
