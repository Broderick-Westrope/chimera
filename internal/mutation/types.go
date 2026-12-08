package mutation

import "go/types"

// TypeClass is the operator families a type supports. A type parameter
// supports a family only when every type in its constraint does.
type TypeClass struct {
	Numeric bool
	Integer bool
	Float   bool
	Complex bool
	String  bool
	Bool    bool
	// Ordered is true for types < works on: integers, floats and strings.
	Ordered bool
}

// Classify reports the families t supports.
func Classify(t types.Type) TypeClass {
	terms := underlyingTerms(t)
	if len(terms) == 0 {
		return TypeClass{}
	}
	c := TypeClass{Numeric: true, Integer: true, Float: true, Complex: true, String: true, Bool: true, Ordered: true}
	for _, term := range terms {
		b, ok := term.(*types.Basic)
		if !ok {
			return TypeClass{}
		}
		info := b.Info()
		c.Numeric = c.Numeric && info&types.IsNumeric != 0
		c.Integer = c.Integer && info&types.IsInteger != 0
		c.Float = c.Float && info&types.IsFloat != 0
		c.Complex = c.Complex && info&types.IsComplex != 0
		c.String = c.String && info&types.IsString != 0
		c.Bool = c.Bool && info&types.IsBoolean != 0
		c.Ordered = c.Ordered && info&types.IsOrdered != 0
	}
	return c
}

func isNumeric(t types.Type) bool {
	return Classify(t).Numeric
}

// underlyingTerms is the underlying types t can be: one for an ordinary
// type, the constraint's terms for a type parameter, none when unknown.
func underlyingTerms(t types.Type) []types.Type {
	if t == nil {
		return nil
	}
	t = types.Unalias(t)
	tp, ok := t.(*types.TypeParam)
	if !ok {
		return []types.Type{t.Underlying()}
	}
	iface, ok := tp.Constraint().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	return interfaceTerms(iface, 0)
}

func interfaceTerms(iface *types.Interface, depth int) []types.Type {
	if depth > 8 {
		return nil
	}
	var terms []types.Type
	for i := range iface.NumEmbeddeds() {
		switch e := types.Unalias(iface.EmbeddedType(i)).(type) {
		case *types.Union:
			for j := range e.Len() {
				terms = append(terms, termTypes(e.Term(j).Type(), depth)...)
			}
		default:
			terms = append(terms, termTypes(e, depth)...)
		}
	}
	return terms
}

func termTypes(t types.Type, depth int) []types.Type {
	if inner, ok := t.Underlying().(*types.Interface); ok {
		return interfaceTerms(inner, depth+1)
	}
	return []types.Type{t.Underlying()}
}
