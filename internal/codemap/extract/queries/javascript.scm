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
