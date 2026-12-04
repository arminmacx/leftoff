; JSX: <Button /> uses the component Button as a call does. Lower-case
; names are the page's own elements (div, span, motion.div), not the project's.

(jsx_opening_element name: (identifier) @name (#match? @name "^[A-Z]")) @ref.call
(jsx_self_closing_element name: (identifier) @name (#match? @name "^[A-Z]")) @ref.call
(jsx_opening_element
  name: (member_expression object: (_) @qualifier property: (property_identifier) @name)
  (#match? @name "^[A-Z]")) @ref.call
(jsx_self_closing_element
  name: (member_expression object: (_) @qualifier property: (property_identifier) @name)
  (#match? @name "^[A-Z]")) @ref.call
