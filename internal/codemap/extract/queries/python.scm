; Python: what leftoff's code map records (see go.scm for the capture names).
; A function inside a class is recorded as a method. @doc is a docstring.

(class_definition name: (identifier) @name) @def.class
(class_definition
  name: (identifier) @name
  body: (block . (string) @doc)) @def.class

(function_definition name: (identifier) @name) @def.function
(function_definition
  name: (identifier) @name
  body: (block . (string) @doc)) @def.function

; Module-level names only (not locals). This grammar puts a statement's
; assignment or docstring string straight under its module or block.
(module (assignment left: (identifier) @name) @def.var)

(class_definition
  superclasses: (argument_list [
    (identifier) @name
    (attribute object: (_) @qualifier attribute: (identifier) @name)
  ]) @ref.inherit)

(call function: (identifier) @name) @ref.call
(call function: (attribute object: (_) @qualifier attribute: (identifier) @name)) @ref.call

(import_statement name: (dotted_name) @name) @ref.import
(import_statement name: (aliased_import name: (dotted_name) @name alias: (identifier) @alias)) @ref.import
(import_from_statement
  module_name: [(dotted_name) (relative_import)] @qualifier
  name: (dotted_name) @name) @ref.import
(import_from_statement
  module_name: [(dotted_name) (relative_import)] @qualifier
  name: (aliased_import name: (dotted_name) @name alias: (identifier) @alias)) @ref.import
