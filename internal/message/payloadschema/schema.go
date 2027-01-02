// Package payloadschema supplies the explicit, versioned domain protobuf mapping.
// It does not marshal application data or make authorization decisions.
package payloadschema

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/thtpark/fdn/internal/domain"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

const Package = "fdn.payload.v1"
const DomainPackage = "github.com/thtpark/fdn/internal/domain"
const MaxDepth = 32

//go:embed fields.json
var fieldJSON []byte

type Number struct {
	ID   int32  `json:"id"`
	Name string `json:"name"`
}

type Field struct {
	Index  []int
	Type   reflect.Type
	Number Number
}

var numbers = sync.OnceValue(func() map[string]map[string]Number {
	var out map[string]map[string]Number
	if err := json.Unmarshal(fieldJSON, &out); err != nil {
		panic("invalid checked-in protobuf field mapping")
	}
	return out
})

// Numbers returns a copy so generation cannot mutate the runtime contract.
func Numbers() map[string]map[string]Number {
	result := make(map[string]map[string]Number)
	for name, fields := range numbers() {
		result[name] = make(map[string]Number)
		for field, number := range fields {
			result[name][field] = number
		}
	}
	return result
}

func IsBytes(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8
}

func Name(t reflect.Type) (string, error) {
	return typeName(t, 0)
}

func typeName(t reflect.Type, depth int) (string, error) {
	if depth > MaxDepth {
		return "", fmt.Errorf("protobuf schema nesting limit exceeded")
	}
	switch t.Kind() {
	case reflect.String:
		return "String", nil
	case reflect.Bool:
		return "Bool", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "Signed", nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "Unsigned", nil
	case reflect.Ptr, reflect.Slice, reflect.Map:
		if IsBytes(t) {
			return "Bytes", nil
		}
		if t.Kind() == reflect.Map && t.Key().Kind() != reflect.String {
			return "", fmt.Errorf("only string-keyed protobuf maps are supported")
		}
		child, err := typeName(t.Elem(), depth+1)
		if err != nil {
			return "", err
		}
		prefix := map[reflect.Kind]string{reflect.Ptr: "Pointer_", reflect.Slice: "List_", reflect.Map: "Map_"}[t.Kind()]
		return prefix + child, nil
	case reflect.Struct:
		if t.PkgPath() != DomainPackage {
			base, err := overlayBase(t)
			if err != nil {
				return "", err
			}
			return typeName(base, depth+1)
		}
		if strings.HasPrefix(t.Name(), "Page[") && t.NumField() == 2 &&
			t.Field(0).Name == "Items" && t.Field(0).Type.Kind() == reflect.Slice &&
			t.Field(1).Name == "NextCursor" && t.Field(1).Type.Kind() == reflect.String {
			child, err := typeName(t.Field(0).Type.Elem(), depth+1)
			return "Page_" + child, err
		}
		if _, ok := numbers()[t.Name()]; !ok {
			return "", fmt.Errorf("unregistered protobuf struct")
		}
		return "Go_" + t.Name(), nil
	default:
		return "", fmt.Errorf("unsupported protobuf kind")
	}
}

// A local operation-input overlay may shadow a registered embedded DTO field.
// It reuses that exact field ID and protobuf shape, never inventing new fields.
func overlayBase(t reflect.Type) (reflect.Type, error) {
	var base reflect.Type
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			if base != nil || field.Type.PkgPath() != DomainPackage || numbers()[field.Type.Name()] == nil {
				return nil, fmt.Errorf("unsupported protobuf DTO overlay")
			}
			base = field.Type
		}
	}
	if base == nil {
		return nil, fmt.Errorf("unregistered protobuf struct")
	}
	return base, nil
}

func fieldType(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Ptr {
		return t.Elem()
	}
	return t
}

// Fields flattens embedded domain DTOs using the checked-in field numbers.
// Declaration order, JSON omission options and Go map iteration never assign IDs.
func Fields(t reflect.Type) ([]Field, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("unsupported protobuf struct")
	}
	if t.PkgPath() != DomainPackage {
		base, err := overlayBase(t)
		if err != nil {
			return nil, err
		}
		fields, err := Fields(base)
		if err != nil {
			return nil, err
		}
		byName := make(map[string]int)
		baseIndex := -1
		for i := 0; i < t.NumField(); i++ {
			if t.Field(i).Anonymous {
				baseIndex = i
			}
		}
		for i := range fields {
			byName[fields[i].Number.Name] = i
			fields[i].Index = append([]int{baseIndex}, fields[i].Index...)
		}
		shadowed := make(map[string]bool)
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			if field.Anonymous {
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			index, exists := byName[name]
			if !exists || !field.IsExported() || shadowed[name] {
				return nil, fmt.Errorf("unknown or ambiguous protobuf overlay field")
			}
			expected, err := Name(fieldType(fields[index].Type))
			if err != nil {
				return nil, err
			}
			actual, err := Name(fieldType(field.Type))
			if err != nil || actual != expected {
				return nil, fmt.Errorf("protobuf overlay changes a registered field type")
			}
			fields[index].Index, fields[index].Type = []int{i}, field.Type
			shadowed[name] = true
		}
		return fields, nil
	}
	if _, err := Name(t); err != nil {
		return nil, err
	}
	mapping := numbers()[t.Name()]
	if strings.HasPrefix(t.Name(), "Page[") {
		mapping = map[string]Number{"Items": {1, "items"}, "NextCursor": {2, "next_cursor"}}
	}
	var result []Field
	seen := make(map[int32]bool)
	var visit func(reflect.Type, []int) error
	visit = func(current reflect.Type, path []int) error {
		for i := 0; i < current.NumField(); i++ {
			field := current.Field(i)
			index := append(slices.Clone(path), i)
			if field.Anonymous && field.Type.Kind() == reflect.Struct {
				if err := visit(field.Type, index); err != nil {
					return err
				}
				continue
			}
			number, ok := mapping[field.Name]
			if !field.IsExported() || !ok || number.ID < 1 || number.ID > (1<<29)-1 ||
				(number.ID >= 19000 && number.ID <= 19999) || seen[number.ID] {
				return fmt.Errorf("domain fields do not match the protobuf contract")
			}
			if _, err := Name(field.Type); err != nil {
				return err
			}
			if tag := strings.Split(field.Tag.Get("json"), ",")[0]; tag != number.Name {
				return fmt.Errorf("domain field name does not match the protobuf contract")
			}
			seen[number.ID] = true
			result = append(result, Field{Index: index, Type: field.Type, Number: number})
		}
		return nil
	}
	if err := visit(t, nil); err != nil {
		return nil, err
	}
	slices.SortFunc(result, func(a, b Field) int { return int(a.Number.ID - b.Number.ID) })
	return result, nil
}

type builder struct {
	messages map[string]*descriptorpb.DescriptorProto
}

func scalar(name string, kind descriptorpb.FieldDescriptorProto_Type) *descriptorpb.FieldDescriptorProto {
	return &descriptorpb.FieldDescriptorProto{
		Name: proto.String(name), Number: proto.Int32(1), Type: kind.Enum(),
		Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
	}
}

func optional(field *descriptorpb.FieldDescriptorProto, message *descriptorpb.DescriptorProto) {
	field.Proto3Optional = proto.Bool(true)
	field.OneofIndex = proto.Int32(int32(len(message.OneofDecl)))
	message.OneofDecl = append(message.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: proto.String("_" + field.GetName())})
}

func messageField(name string, id int32, typeName string, repeated bool) *descriptorpb.FieldDescriptorProto {
	label := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	if repeated {
		label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED
	}
	return &descriptorpb.FieldDescriptorProto{
		Name: proto.String(name), Number: proto.Int32(id), Label: label.Enum(),
		Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String("." + Package + "." + typeName),
	}
}

func (b *builder) add(t reflect.Type, depth int) (string, error) {
	if depth > MaxDepth {
		return "", fmt.Errorf("protobuf schema nesting limit exceeded")
	}
	name, err := Name(t)
	if err != nil {
		return "", err
	}
	if _, exists := b.messages[name]; exists {
		return name, nil
	}
	m := &descriptorpb.DescriptorProto{Name: proto.String(name)}
	b.messages[name] = m
	var primitive descriptorpb.FieldDescriptorProto_Type
	switch t.Kind() {
	case reflect.String:
		primitive = descriptorpb.FieldDescriptorProto_TYPE_STRING
	case reflect.Bool:
		primitive = descriptorpb.FieldDescriptorProto_TYPE_BOOL
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		primitive = descriptorpb.FieldDescriptorProto_TYPE_SINT64
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		primitive = descriptorpb.FieldDescriptorProto_TYPE_UINT64
	case reflect.Slice:
		if IsBytes(t) {
			primitive = descriptorpb.FieldDescriptorProto_TYPE_BYTES
		}
	}
	if primitive != 0 {
		f := scalar("value", primitive)
		optional(f, m)
		m.Field = append(m.Field, f)
		return name, nil
	}
	switch t.Kind() {
	case reflect.Struct:
		fields, err := Fields(t)
		if err != nil {
			return "", err
		}
		used := make(map[int32]bool)
		for _, field := range fields {
			child, err := b.add(fieldType(field.Type), depth+1)
			if err != nil {
				return "", err
			}
			m.Field = append(m.Field, messageField(field.Number.Name, field.Number.ID, child, false))
			used[field.Number.ID] = true
		}
		for _, number := range numbers()[t.Name()] {
			if !used[number.ID] {
				m.ReservedRange = append(m.ReservedRange, &descriptorpb.DescriptorProto_ReservedRange{
					Start: proto.Int32(number.ID), End: proto.Int32(number.ID + 1),
				})
				m.ReservedName = append(m.ReservedName, number.Name)
			}
		}
		slices.SortFunc(m.ReservedRange, func(a, b *descriptorpb.DescriptorProto_ReservedRange) int { return int(a.GetStart() - b.GetStart()) })
		slices.Sort(m.ReservedName)
	case reflect.Ptr:
		child, err := b.add(t.Elem(), depth+1)
		if err != nil {
			return "", err
		}
		m.Field = append(m.Field, messageField("value", 1, child, false))
	case reflect.Slice, reflect.Map:
		child, err := b.add(t.Elem(), depth+1)
		if err != nil {
			return "", err
		}
		if t.Kind() == reflect.Map {
			entry := &descriptorpb.DescriptorProto{Name: proto.String(name + "_Entry")}
			key := scalar("key", descriptorpb.FieldDescriptorProto_TYPE_STRING)
			optional(key, entry)
			entry.Field = append(entry.Field, key, messageField("value", 2, child, false))
			b.messages[entry.GetName()] = entry
			child = entry.GetName()
		}
		m.Field = append(m.Field, messageField("items", 1, child, true))
		present := scalar("present", descriptorpb.FieldDescriptorProto_TYPE_BOOL)
		present.Number = proto.Int32(2)
		m.Field = append(m.Field, present)
	default:
		return "", fmt.Errorf("unsupported protobuf kind")
	}
	return name, nil
}

func build(types []reflect.Type) (*descriptorpb.FileDescriptorProto, error) {
	b := &builder{messages: make(map[string]*descriptorpb.DescriptorProto)}
	for _, t := range types {
		if _, err := b.add(t, 0); err != nil {
			return nil, err
		}
	}
	file := &descriptorpb.FileDescriptorProto{
		Name: proto.String("fdn_payload.proto"), Package: proto.String(Package), Syntax: proto.String("proto3"),
	}
	for _, m := range b.messages {
		file.MessageType = append(file.MessageType, m)
	}
	slices.SortFunc(file.MessageType, func(a, b *descriptorpb.DescriptorProto) int { return strings.Compare(a.GetName(), b.GetName()) })
	return file, nil
}

func Descriptor(t reflect.Type) (protoreflect.MessageDescriptor, error) {
	file, err := build([]reflect.Type{t})
	if err != nil {
		return nil, err
	}
	descriptor, err := protodesc.NewFile(file, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid protobuf schema: %w", err)
	}
	name, _ := Name(t)
	return descriptor.Messages().ByName(protoreflect.Name(name)), nil
}

// The three rollout DTOs are used only by two separately fingerprinted
// operations. Every other DTO remains in the session-wide S2 contract.
func rolloutRoot(t reflect.Type) bool {
	switch t {
	case reflect.TypeFor[domain.UpgradeRollout](), reflect.TypeFor[domain.Page[domain.UpgradeRollout]](),
		reflect.TypeFor[domain.UpgradeRolloutStep](), reflect.TypeFor[domain.Page[domain.UpgradeRolloutStep]](),
		reflect.TypeFor[domain.UpgradeRolloutRequest](), reflect.TypeFor[domain.Page[domain.UpgradeRolloutRequest]]():
		return true
	}
	return false
}

func contractFile(types []reflect.Type) (*descriptorpb.FileDescriptorProto, error) {
	for _, t := range types {
		types = append(types, reflect.SliceOf(t), reflect.MapOf(reflect.TypeFor[string](), t))
	}
	file, err := build(types)
	if err != nil {
		return nil, err
	}
	if _, err := protodesc.NewFile(file, nil); err != nil {
		return nil, err
	}
	return file, nil
}

// Contracts renders the base handshake schema and its rollout-only extension.
// Dependencies shared with existing operations must be imported, never copied.
func Contracts() (base, rollout string, err error) {
	common := []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[bool](), reflect.TypeFor[int64](),
		reflect.TypeFor[uint64](), reflect.TypeFor[[]byte]()}
	var extra []reflect.Type
	for _, t := range Types {
		switch t {
		case reflect.TypeFor[domain.OperationRecovery](), reflect.TypeFor[domain.Page[domain.OperationRecovery]](),
			reflect.TypeFor[domain.OperationRecoverySnapshot](), reflect.TypeFor[domain.Page[domain.OperationRecoverySnapshot]](),
			reflect.TypeFor[domain.OperationRecoveryReport](), reflect.TypeFor[domain.Page[domain.OperationRecoveryReport]](),
			reflect.TypeFor[domain.OperationRecheck](), reflect.TypeFor[domain.Page[domain.OperationRecheck]](),
			reflect.TypeFor[domain.OperationRecheckReceipt](), reflect.TypeFor[domain.Page[domain.OperationRecheckReceipt]]():
			continue
		case reflect.TypeFor[domain.HistoryPage](), reflect.TypeFor[domain.Page[domain.HistoryPage]](),
			reflect.TypeFor[domain.ProtocolManifest](), reflect.TypeFor[domain.Page[domain.ProtocolManifest]](),
			reflect.TypeFor[domain.ProtocolNotice](), reflect.TypeFor[domain.Page[domain.ProtocolNotice]](),
			reflect.TypeFor[domain.ProtocolAck](), reflect.TypeFor[domain.Page[domain.ProtocolAck]](),
			reflect.TypeFor[domain.Settlement](), reflect.TypeFor[domain.Page[domain.Settlement]](),
			reflect.TypeFor[domain.VersionHistory](), reflect.TypeFor[domain.Page[domain.VersionHistory]](),
			reflect.TypeFor[domain.VersionEntry](), reflect.TypeFor[domain.Page[domain.VersionEntry]]():
			continue
		case reflect.TypeFor[domain.AlertGroup](), reflect.TypeFor[domain.Page[domain.AlertGroup]](),
			reflect.TypeFor[domain.AlertOccurrence](), reflect.TypeFor[domain.Page[domain.AlertOccurrence]]():
			// Alert grouping metadata belongs only to the alert grouping extension.
			continue
		case reflect.TypeFor[domain.ResponsibilityHandoff](), reflect.TypeFor[domain.Page[domain.ResponsibilityHandoff]](),
			reflect.TypeFor[domain.ResponsibilityHandoffItem](), reflect.TypeFor[domain.Page[domain.ResponsibilityHandoffItem]](),
			reflect.TypeFor[domain.ResponsibilityHandoffRequest](), reflect.TypeFor[domain.Page[domain.ResponsibilityHandoffRequest]](),
			reflect.TypeFor[domain.ResponsibilityHandoffTask](), reflect.TypeFor[domain.Page[domain.ResponsibilityHandoffTask]]():
			// These nested messages belong only to the responsibility extension.
			continue
		case reflect.TypeFor[domain.TaskCoordination](), reflect.TypeFor[domain.Page[domain.TaskCoordination]]():
			// Task coordination is nested exclusively in the task extension.
			// Do not register its standalone page, map and list in the base.
			continue
		}
		if rolloutRoot(t) {
			extra = append(extra, t)
		} else {
			common = append(common, t)
		}
	}
	core, err := contractFile(common)
	if err != nil {
		return "", "", err
	}
	extension, err := contractFile(extra)
	if err != nil {
		return "", "", err
	}
	shared := make(map[string]bool, len(core.MessageType))
	for _, m := range core.MessageType {
		shared[m.GetName()] = true
	}
	extension.MessageType = slices.DeleteFunc(extension.MessageType, func(m *descriptorpb.DescriptorProto) bool {
		return shared[m.GetName()]
	})
	// These fields are versioned with their respective operations. Keep the
	// base descriptor byte-identical so installed maintenance receivers can join.
	core.MessageType = slices.DeleteFunc(core.MessageType, func(m *descriptorpb.DescriptorProto) bool {
		return m.GetName() == "Go_TaskCoordination" || handoffMessages[m.GetName()] || alertGroupingMessages[m.GetName()]
	})
	for _, m := range core.MessageType {
		switch m.GetName() {
		case "Go_Task", "Go_TaskChange", "Go_TaskRequest", "Go_Project", "Go_GrantRequest":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				switch f.GetName() {
				case "skip_verification", "management_key", "management_subject", "management_evidence", "verification_only", "verifiers",
					"coordination", "pending_dependencies", "coordination_since", "escalated_at", "dependency_revision":
					return true
				}
				return false
			})
		case "Go_ListQuery":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "owner_id" || f.GetName() == "depends_on"
			})
		case "Go_Responsibility", "Go_ResponsibilityRequest":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "tools" || f.GetName() == "handoff"
			})
		case "Go_ProviderCatalogBinding":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "allow_unverified_codex"
			})
		case "Go_ProviderModelCatalog":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "suggested_models"
			})
		case "Go_Message":
			m.Field = slices.DeleteFunc(m.Field, func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetName() == "alert"
			})
		}
	}
	// The base contract's trailing blank line is part of the deployed handshake.
	return renderContract(core, ""), strings.TrimSuffix(renderContract(extension, "internal/message/payload.proto"), "\n"), nil
}

func renderContract(file *descriptorpb.FileDescriptorProto, dependency string) string {
	var text strings.Builder
	text.WriteString("// Code generated by tools/protocol; DO NOT EDIT.\n")
	text.WriteString("// Explicit IDs are locked in payloadschema/fields.json. See README.md.\n")
	text.WriteString("syntax = \"proto3\";\n\npackage " + Package + ";\n\n")
	if dependency != "" {
		text.WriteString("import " + strconv.Quote(dependency) + ";\n\n")
	}
	for _, m := range file.MessageType {
		text.WriteString("message " + m.GetName() + " {\n")
		for _, r := range m.ReservedRange {
			text.WriteString("  reserved " + strconv.Itoa(int(r.GetStart())) + ";\n")
		}
		for _, n := range m.ReservedName {
			text.WriteString("  reserved " + strconv.Quote(n) + ";\n")
		}
		for _, f := range m.Field {
			prefix := ""
			if f.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED {
				prefix = "repeated "
			} else if f.GetProto3Optional() {
				prefix = "optional "
			}
			kind := strings.ToLower(strings.TrimPrefix(f.GetType().String(), "TYPE_"))
			if f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
				kind = strings.TrimPrefix(f.GetTypeName(), "."+Package+".")
			}
			text.WriteString("  " + prefix + kind + " " + f.GetName() + " = " + strconv.Itoa(int(f.GetNumber())) + ";\n")
		}
		text.WriteString("}\n\n")
	}
	return text.String()
}

// TaskContract describes the exact task payloads, including containers
// returned by ownership, listing and report. The extension imports common
// message types. Old peers cannot send these calls under a legacy name.
func TaskContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.Project](), reflect.TypeFor[domain.GrantRequest](),
		reflect.TypeFor[domain.TaskRequest](), reflect.TypeFor[domain.TaskChange](),
		reflect.TypeFor[domain.ListQuery](), reflect.TypeFor[domain.Page[domain.Task]](),
		reflect.TypeFor[domain.ReportOutcome](),
	})
	if err != nil {
		return "", err
	}
	names := map[string]bool{
		"Go_Project": true, "Go_GrantRequest": true, "List_Go_Project": true,
		"Go_ProviderCatalogBinding": true, "Go_ReportOutcome": true, "Go_ListQuery": true,
		"Go_TaskRequest": true, "Go_TaskChange": true, "Go_TaskCoordination": true,
		"Go_Task": true, "List_Go_Task": true, "Page_Go_Task": true,
	}
	return operationContract(file, names, "Policy_"), nil
}

// CatalogContract describes the provider-catalog and preference payloads
// carrying saved Codex suggestions and explicit Founder catalog bindings.
// The extension imports common message types from the frozen base contract.
func CatalogContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.ProviderCatalogRequest](),
		reflect.TypeFor[domain.ComputerModelOptions](),
		reflect.TypeFor[domain.AgentModelOptions](),
		reflect.TypeFor[domain.AgentPreferencesRequest](),
	})
	if err != nil {
		return "", err
	}
	names := map[string]bool{
		"Go_ProviderCatalogBinding":     true,
		"Go_ProviderModelCatalog":       true,
		"List_Go_ProviderModelCatalog":  true,
		"Go_ProviderCatalogObservation": true,
		"Go_ProviderCatalogRequest":     true,
		"Go_ComputerModelOptions":       true,
		"List_Go_ComputerModelOptions":  true,
		"Go_AgentModelOptions":          true,
		"Go_AgentPreferencesRequest":    true,
	}
	return operationContract(file, names, "Catalog_"), nil
}

var handoffMessages = map[string]bool{
	"Go_ResponsibilityHandoff": true, "Go_ResponsibilityHandoffRequest": true,
	"Go_ResponsibilityHandoffItem": true, "List_Go_ResponsibilityHandoffItem": true,
	"Go_ResponsibilityHandoffTask": true, "List_Go_ResponsibilityHandoffTask": true,
}

// ResponsibilityContract binds the tool names and ownership handoffs.
// Every operation returns the definition, either directly or in a page.
func ResponsibilityContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.ResponsibilityRequest](),
		reflect.TypeFor[domain.Page[domain.Responsibility]](),
	})
	if err != nil {
		return "", err
	}
	names := map[string]bool{
		"Go_Responsibility":        true,
		"Go_ResponsibilityRequest": true,
		"List_Go_Responsibility":   true,
		"Page_Go_Responsibility":   true,
	}
	for name := range handoffMessages {
		names[name] = true
	}
	return operationContract(file, names, "Tools_"), nil
}

// Rename the operation-specific messages and their references together.
// Everything else comes from the frozen base contract via import.
func operationContract(file *descriptorpb.FileDescriptorProto, names map[string]bool, prefix string) string {
	file.MessageType = slices.DeleteFunc(file.MessageType, func(m *descriptorpb.DescriptorProto) bool { return !names[m.GetName()] })
	for _, m := range file.MessageType {
		m.Name = proto.String(prefix + m.GetName())
		for _, f := range m.Field {
			name := strings.TrimPrefix(f.GetTypeName(), "."+Package+".")
			if names[name] {
				f.TypeName = proto.String("." + Package + "." + prefix + name)
			}
		}
	}
	return strings.TrimSuffix(renderContract(file, "internal/message/payload.proto"), "\n")
}

// EvolutionContract freezes the small bootstrap independently of ordinary
// task, catalog, and rollout descriptors.
func EvolutionContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.ProtocolManifest](), reflect.TypeFor[domain.ProtocolNotice](), reflect.TypeFor[domain.ProtocolAck](), reflect.TypeFor[domain.Settlement](), reflect.TypeFor[domain.VersionHistory](), reflect.TypeFor[domain.VersionEntry](),
	})
	if err != nil {
		return "", err
	}
	return operationContract(file, map[string]bool{
		"Go_ProtocolManifest": true, "Go_ProtocolNotice": true, "Go_ProtocolAck": true, "Go_Settlement": true, "Go_VersionHistory": true, "Go_VersionEntry": true,
		"List_Go_ProtocolNotice": true, "List_Go_VersionEntry": true,
	}, "Evolution_"), nil
}

// RecoveryContract is negotiated independently of the heartbeat and base.
func RecoveryContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.OperationRecoverySnapshot](), reflect.TypeFor[domain.OperationRecoveryReport](),
		reflect.TypeFor[domain.OperationRecheck](), reflect.TypeFor[domain.OperationRecheckReceipt](),
	})
	if err != nil {
		return "", err
	}
	return operationContract(file, map[string]bool{
		"Go_OperationRecovery": true, "List_Go_OperationRecovery": true,
		"Go_OperationRecoverySnapshot": true, "Go_OperationRecoveryReport": true,
		"Go_OperationRecheck": true, "Go_OperationRecheckReceipt": true,
	}, "Recovery_"), nil
}

var alertGroupingMessages = map[string]bool{
	"Go_AlertGroup": true, "Go_AlertOccurrence": true, "List_Go_AlertOccurrence": true,
}

// AlertGroupingContract binds the additive structured alert grouping metadata
// on Message while keeping the frozen S2 payload.proto descriptor unchanged.
func AlertGroupingContract() (string, error) {
	file, err := contractFile([]reflect.Type{
		reflect.TypeFor[domain.Page[domain.Message]](),
		reflect.TypeFor[domain.AssistanceHelp](),
	})
	if err != nil {
		return "", err
	}
	names := map[string]bool{
		"Go_Message":        true,
		"List_Go_Message":   true,
		"Page_Go_Message":   true,
		"Go_AssistanceHelp": true,
	}
	for name := range alertGroupingMessages {
		names[name] = true
	}
	return operationContract(file, names, "Alert_"), nil
}

// HistoryContract keeps the paged read separate from the frozen bootstrap.
// The entry projection is pinned alongside the page for independent evolution.
func HistoryContract() (string, error) {
	file, err := contractFile([]reflect.Type{reflect.TypeFor[domain.HistoryPage]()})
	if err != nil {
		return "", err
	}
	return operationContract(file, map[string]bool{
		"Go_HistoryPage": true, "Go_VersionEntry": true, "List_Go_VersionEntry": true,
	}, "History_"), nil
}
