package toml

import "sync"

// Field plans depend on both the tag key and the struct type. Select the
// per-tag caches once in SetTagName so field lookups only hash the type.
type tagPlans struct {
	name        string
	encPlans    sync.Map // reflect.Type -> *encPlan
	structPlans sync.Map // reflect.Type -> *structPlan
}

var (
	defaultPlans = tagPlans{name: "toml"}
	customPlans  sync.Map // string -> *tagPlans
)

func plansForTag(name string) *tagPlans {
	if name == "" || name == defaultPlans.name {
		return &defaultPlans
	}
	if plans, ok := customPlans.Load(name); ok {
		return plans.(*tagPlans)
	}
	plans, _ := customPlans.LoadOrStore(name, &tagPlans{name: name})
	return plans.(*tagPlans)
}

// A zero-value configuration uses the same plans as SetTagName("toml").
func (p *tagPlans) orDefault() *tagPlans {
	if p == nil {
		return &defaultPlans
	}
	return p
}
