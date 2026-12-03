; Go: what leftoff's code map records.
; @def.<kind> marks a definition and @name its name; @receiver names the type
; a method belongs to. @ref.<kind> marks a use: @name is what is used,
; @qualifier what it is reached through (fmt in fmt.Println), @alias an
; import's local name.

(function_declaration name: (identifier) @name) @def.function

(method_declaration
  receiver: (parameter_list
    (parameter_declaration
      type: [
        (type_identifier) @receiver
        (pointer_type (type_identifier) @receiver)
        (generic_type type: (type_identifier) @receiver)
        (pointer_type (generic_type type: (type_identifier) @receiver))
      ]))
  name: (field_identifier) @name) @def.method

(type_spec name: (type_identifier) @name type: (struct_type)) @def.struct
(type_spec name: (type_identifier) @name type: (interface_type)) @def.interface
(type_spec
  name: (type_identifier) @name
  type: [
    (type_identifier) (qualified_type) (pointer_type) (slice_type) (map_type)
    (array_type) (function_type) (channel_type) (generic_type)
  ]) @def.type
(type_alias name: (type_identifier) @name) @def.type

; Package-level constants and variables only (not locals). A spec can name
; several (const a, b = 1, 2): its names are its direct identifier children
; (the name: field marks only the first); grouped vars sit in a var_spec_list.
(source_file (const_declaration (const_spec (identifier) @name) @def.const))
(source_file (var_declaration (var_spec (identifier) @name) @def.var))
(source_file (var_declaration (var_spec_list (var_spec (identifier) @name) @def.var)))

(call_expression function: (identifier) @name) @ref.call
(call_expression
  function: (selector_expression
    operand: (_) @qualifier
    field: (field_identifier) @name)) @ref.call

; Generic calls: F[int](x) reads as a conversion to a generic type;
; pkg.F[int]() as a call of an index expression.
(type_conversion_expression type: (generic_type type: (type_identifier) @name)) @ref.call
(call_expression function: (index_expression operand: (identifier) @name)) @ref.call
(call_expression
  function: (index_expression
    operand: (selector_expression
      operand: (_) @qualifier
      field: (field_identifier) @name))) @ref.call

(import_spec name: (package_identifier) @alias path: (interpreted_string_literal) @name) @ref.import
(import_spec !name path: (interpreted_string_literal) @name) @ref.import
