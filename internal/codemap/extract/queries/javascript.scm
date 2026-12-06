; JavaScript's own (with ecma.scm and jsx.scm).

(class_declaration name: (identifier) @name) @def.class
; A function kept in a class field (handle = () => ...) is a method.
(class_body
  (field_definition
    property: [(property_identifier) (private_property_identifier)] @name
    value: [(arrow_function) (function_expression)]) @def.method)

(class_heritage [
  (identifier) @name
  (member_expression object: (_) @qualifier property: (property_identifier) @name)
]) @ref.inherit

; A class from a mixin, class Q extends M(P), comes from the classes passed
; (@ref.mixin: not a base whose methods super reaches, which is M's class).
(class_heritage (call_expression arguments: (arguments [
  (identifier) @name
  (member_expression object: (_) @qualifier property: (property_identifier) @name)
  (call_expression arguments: (arguments (identifier) @name))
]))) @ref.mixin
