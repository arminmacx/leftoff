; TypeScript's own (with ecma.scm, and jsx.scm for .tsx). Signatures
; without a body (interface members, abstract methods, overloads) are not
; definitions: a call reaches the code that implements them.

(class_declaration name: (type_identifier) @name) @def.class
(abstract_class_declaration name: (type_identifier) @name) @def.class
(interface_declaration name: (type_identifier) @name) @def.interface
(type_alias_declaration name: (type_identifier) @name) @def.type
(enum_declaration name: (identifier) @name) @def.enum
; A function kept in a class field (handle = () => ...) is a method.
(class_body
  (public_field_definition
    name: [(property_identifier) (private_property_identifier)] @name
    value: [(arrow_function) (function_expression)]) @def.method)

(extends_clause value: [
  (identifier) @name
  (member_expression object: (_) @qualifier property: (property_identifier) @name)
]) @ref.inherit

; A class from a mixin, class Q extends M(P), comes from the classes passed
; (@ref.mixin: not a base whose methods super reaches, which is M's class).
(extends_clause value: (call_expression arguments: (arguments [
  (identifier) @name
  (member_expression object: (_) @qualifier property: (property_identifier) @name)
  (call_expression arguments: (arguments (identifier) @name))
]))) @ref.mixin
(implements_clause [
  (type_identifier) @name
  (nested_type_identifier module: (_) @qualifier name: (type_identifier) @name)
]) @ref.inherit

(export_statement "default" declaration: (abstract_class_declaration name: (type_identifier) @name)) @ref.export

; import fs = require('fs')
(import_statement
  (import_require_clause (identifier) @alias source: (string (string_fragment) @name))) @ref.import
