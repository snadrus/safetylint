package good_share_reflect

import "reflect"

type box struct{ N int }

func retain(b *box) {
	go func() { _ = b.N }()
}

func Run() {
	b := &box{}
	retain(b)
	_ = reflect.ValueOf(b).Elem().FieldByName("N").Int()
}
