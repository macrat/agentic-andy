package scenario

import "slices"

// structure は値の流れに関係しない形のエラーを探す。
func (c *checker) structure() {
	s := c.s
	if s.Steps == nil {
		c.errorf("", "steps がありません")
	}
	ids := map[string]bool{}
	inLoop := map[*Step]bool{}
	var mark func([]*Step, bool)
	mark = func(steps []*Step, loop bool) {
		for _, st := range steps {
			inLoop[st] = loop
			mark(st.Then, loop)
			mark(st.Else, loop)
			mark(st.Do, true)
		}
	}
	mark(s.Steps, false)
	for _, f := range s.Functions {
		mark(f.Steps, false)
	}
	for name, f := range s.Functions {
		if !ValidIdent(name) {
			c.errorf("", "関数名 %q は使えません(英数字と _ だけ)", name)
		}
		if f == nil {
			c.errorf("", "関数 %s の中身がありません", name)
			continue
		}
		for _, p := range f.Params {
			if !ValidIdent(p) {
				c.errorf("", "関数 %s の引数名 %q は使えません", name, p)
			}
		}
	}
	for name, m := range s.MCP {
		switch {
		case m == nil || (len(m.Command) == 0) == (m.URL == ""):
			c.errorf("", "MCP サーバー %s には command か url のどちらか一方を書いてください", name)
		case m.URL != "":
			if _, err := OriginOf(m.URL); err != nil {
				c.errorf("", "MCP サーバー %s の url: %v", name, err)
			}
		case m.Secret != "":
			c.errorf("", "MCP サーバー %s: 秘密情報は url のサーバーにだけ渡せます", name)
		}
	}
	s.Walk(func(st *Step, b Block) {
		if st == nil {
			c.errorf("", "%s に空のステップがあります", b.Ref())
			return
		}
		if !ValidIdent(st.ID) {
			c.errorf(st.ID, "ステップの id %q は使えません(英数字と _ だけで、必ず付けます)", st.ID)
		} else if ids[st.ID] {
			c.errorf(st.ID, "ステップの id %s が重複しています", st.ID)
		}
		ids[st.ID] = true
		kind := st.Kind()
		if kind == "" {
			c.errorf(st.ID, "ステップは set・if・for・while・break・call・op・return・fail のどれか 1 つだけを書きます")
			return
		}
		bad := func(field string, present bool) {
			if present {
				c.errorf(st.ID, "%s のステップに %s は書けません", kind, field)
			}
		}
		bad("then/else", kind != KindIf && (st.Then != nil || st.Else != nil))
		bad("do", kind != KindFor && kind != KindWhile && st.Do != nil)
		bad("in", kind != KindFor && st.In != "")
		bad("args", kind != KindOp && st.Args != nil)
		bad("with", kind != KindOp && kind != KindCall && st.With != nil)
		bad("as", kind != KindOp && kind != KindCall && st.As != "")
		bad("limit", kind != KindOp && st.Limit != nil)
		if st.As != "" && !ValidIdent(st.As) {
			c.errorf(st.ID, "変数名 %q は使えません", st.As)
		}
		switch kind {
		case KindSet:
			if len(st.Set) == 0 {
				c.errorf(st.ID, "set に代入する変数がありません")
			}
			for k := range st.Set {
				if !ValidIdent(k) {
					c.errorf(st.ID, "変数名 %q は使えません", k)
				}
			}
		case KindFor:
			if !ValidIdent(st.For) {
				c.errorf(st.ID, "変数名 %q は使えません", st.For)
			}
			if st.In == "" {
				c.errorf(st.ID, "for には in が要ります")
			}
		case KindBreak:
			if !inLoop[st] {
				c.errorf(st.ID, "break は for か while の中にだけ書けます")
			}
		case KindCall:
			f, ok := s.Functions[st.Call]
			if !ok || f == nil {
				c.errorf(st.ID, "関数 %s がありません", st.Call)
				break
			}
			for k := range st.With {
				if !slices.Contains(f.Params, k) {
					c.errorf(st.ID, "関数 %s に引数 %s はありません", st.Call, k)
				}
			}
		case KindOp:
			c.structureOp(st)
		}
	})
}

func (c *checker) structureOp(st *Step) {
	spec := c.cat.Op(st.Op)
	if spec == nil {
		c.errorf(st.ID, "操作 %s はありません", st.Op)
		return
	}
	for k := range st.Args {
		if spec.Arg(k) == nil {
			c.errorf(st.ID, "操作 %s に引数 %s はありません", st.Op, k)
		}
		if _, ok := st.With[k]; ok {
			c.errorf(st.ID, "引数 %s を args と with の両方に書いています", k)
		}
	}
	for k := range st.With {
		a := spec.Arg(k)
		switch {
		case a == nil:
			c.errorf(st.ID, "操作 %s に引数 %s はありません", st.Op, k)
		case a.Literal:
			c.errorf(st.ID, "引数 %s は送り先などを承認の時点で決めるため、args に固定の値で書いてください", k)
		}
	}
	for _, a := range spec.Args {
		_, inArgs := st.Args[a.Name]
		_, inWith := st.With[a.Name]
		if a.Required && !inArgs && !inWith {
			c.errorf(st.ID, "操作 %s には引数 %s が要ります", st.Op, a.Name)
		}
		if inArgs && a.Type != nil && !a.Type.accepts(TypeOf(st.Args[a.Name])) {
			c.errorf(st.ID, "引数 %s は %s でなければなりません", a.Name, a.Type)
		}
	}
	if l := st.Limit; l != nil {
		if l.Max <= 0 {
			c.errorf(st.ID, "limit.max は 1 以上にしてください")
		}
		if _, ok := LimitWindows[l.Per]; !ok {
			c.errorf(st.ID, "limit.per は hour・day・week のどれかです")
		}
	}
}
