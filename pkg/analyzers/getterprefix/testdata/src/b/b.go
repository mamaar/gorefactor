package b

type Owner interface {
	GetOwner() string // want `method Owner.GetOwner has a Get prefix: rename it with rename_method {"type_name":"Owner","method_name":"GetOwner","new_method_name":"Owner","package_path":"b"}`
}
