; JavaScript and TypeScript alike: what leftoff's code map records (see
; go.scm for the capture names). Each language adds its own file
; (javascript.scm, typescript.scm), and jsx.scm where JSX is allowed.

(function_declaration name: (identifier) @name) @def.function
(generator_function_declaration name: (identifier) @name) @def.function
; A function kept in a name: const f = () => ..., let g = function () {}.
(variable_declarator
  name: (identifier) @name
  value: [(arrow_function) (function_expression) (generator_function)]) @def.function
(class_body
  (method_definition name: [(property_identifier) (private_property_identifier)] @name) @def.method)

; CommonJS: exports.f = function ..., module.exports.f = ... define the
; module's f; Foo.prototype.f = ... a method of Foo, and obj.f = function
; ... one of obj (@receiver) when written at the top of the file (inside a
; function it is mostly a handler: button.onclick = () => ...).
(expression_statement (assignment_expression
  left: (member_expression object: (identifier) @_exports property: (property_identifier) @name)
  right: [(function_expression) (arrow_function)]) @def.function
  (#eq? @_exports "exports"))
(expression_statement (assignment_expression
  left: (member_expression
    object: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
    property: (property_identifier) @name)
  right: [(function_expression) (arrow_function)]) @def.function
  (#eq? @_module "module") (#eq? @_exports "exports"))
(program (expression_statement (assignment_expression
  left: (member_expression object: (identifier) @receiver property: (property_identifier) @name)
  right: [(function_expression) (arrow_function)]) @def.method
  (#not-any-of? @receiver "exports" "module")))
(expression_statement (assignment_expression
  left: (member_expression
    object: (member_expression object: (identifier) @receiver property: (property_identifier) @_prototype)
    property: (property_identifier) @name)
  right: [(function_expression) (arrow_function)]) @def.method
  (#eq? @_prototype "prototype"))

; Module-level names only (not locals); a name holding a function is
; recorded as a function (the rule above), one holding require(...) as an import.
(program (lexical_declaration "const" (variable_declarator name: (identifier) @name) @def.const))
(program (lexical_declaration "let" (variable_declarator name: (identifier) @name) @def.var))
(program (variable_declaration (variable_declarator name: (identifier) @name) @def.var))
(program (export_statement declaration: (lexical_declaration "const" (variable_declarator name: (identifier) @name) @def.const)))
(program (export_statement declaration: (lexical_declaration "let" (variable_declarator name: (identifier) @name) @def.var)))
(program (export_statement declaration: (variable_declaration (variable_declarator name: (identifier) @name) @def.var)))

(call_expression function: (identifier) @name) @ref.call
(call_expression
  function: (member_expression
    object: (_) @qualifier
    property: [(property_identifier) (private_property_identifier)] @name)) @ref.call
; new Foo() calls the class.
(new_expression constructor: (identifier) @name) @ref.call
(new_expression
  constructor: (member_expression object: (_) @qualifier property: (property_identifier) @name)) @ref.call

; Imports. A default import is recorded as the name "default" with its
; local name as alias (@default); a namespace import or a module kept in a
; name (import * as ns, const ns = require(...)) by the module, with @alias.
(import_statement
  (import_clause (identifier) @default)
  source: (string (string_fragment) @qualifier)) @ref.import
(import_statement
  (import_clause (named_imports (import_specifier name: (identifier) @name !alias)))
  source: (string (string_fragment) @qualifier)) @ref.import
(import_statement
  (import_clause (named_imports (import_specifier name: (identifier) @name alias: (identifier) @alias)))
  source: (string (string_fragment) @qualifier)) @ref.import
(import_statement
  (import_clause (namespace_import (identifier) @alias))
  source: (string (string_fragment) @name)) @ref.import
(variable_declarator
  name: (identifier) @alias
  value: (call_expression
    function: (identifier) @_require
    arguments: (arguments . (string (string_fragment) @name) .))
  (#eq? @_require "require")) @ref.import
(variable_declarator
  name: (object_pattern (shorthand_property_identifier_pattern) @name)
  value: (call_expression
    function: (identifier) @_require
    arguments: (arguments . (string (string_fragment) @qualifier) .))
  (#eq? @_require "require")) @ref.import
(variable_declarator
  name: (object_pattern (pair_pattern key: (property_identifier) @name value: (identifier) @alias))
  value: (call_expression
    function: (identifier) @_require
    arguments: (arguments . (string (string_fragment) @qualifier) .))
  (#eq? @_require "require")) @ref.import
(variable_declarator
  name: (identifier) @alias
  value: (member_expression
    object: (call_expression
      function: (identifier) @_require
      arguments: (arguments . (string (string_fragment) @qualifier) .))
    property: (property_identifier) @name)
  (#eq? @_require "require")) @ref.import

; Re-exports pass a name on (export { a } from './a', export * from './b'):
; recorded like imports, so a name imported from an index file is followed
; to the file that defines it.
(export_statement
  (export_clause (export_specifier name: (identifier) @name !alias))
  source: (string (string_fragment) @qualifier)) @ref.import
(export_statement
  (export_clause (export_specifier name: (identifier) @name alias: (identifier) @alias))
  source: (string (string_fragment) @qualifier)) @ref.import
(export_statement "*" @name source: (string (string_fragment) @qualifier)) @ref.import
; JavaScript's grammar keeps "default" as a keyword here: export { default }
; from, export { default as y } from, import { default as z } from.
(export_statement (export_clause (export_specifier "default" @name !alias))
  source: (string (string_fragment) @qualifier)) @ref.import
(export_statement (export_clause (export_specifier "default" @name alias: (identifier) @alias))
  source: (string (string_fragment) @qualifier)) @ref.import
(import_statement (import_clause (named_imports (import_specifier "default" @name alias: (identifier) @alias)))
  source: (string (string_fragment) @qualifier)) @ref.import
; export * as ns from './x': the module, under the name ns.
(export_statement (namespace_export (identifier) @alias) source: (string (string_fragment) @name)) @ref.import

; The module's default export (@ref.export names the definition): export
; default function f, export default class C, export default f, export { f as default }.
(export_statement "default" declaration: [
  (function_declaration name: (identifier) @name)
  (generator_function_declaration name: (identifier) @name)
  (class_declaration name: (_) @name)
]) @ref.export
(export_statement "default" value: (identifier) @name) @ref.export
; A definition exported under another name (@alias): export { c as b }
; (as default: the default export, no alias), and at the top of the file
; CommonJS's exports.b = c, module.exports.b = c, module.exports = { b: c }
; (exports.default = c is a renamed export: require gives the object).
(export_statement
  (export_clause (export_specifier name: (identifier) @name alias: (identifier) @alias))
  !source) @ref.export
; JavaScript's grammar keeps "as default" as a keyword, not an alias.
(export_statement
  (export_clause (export_specifier name: (identifier) @name "default"))
  !source) @ref.export
(program
  (expression_statement (assignment_expression
    left: (member_expression object: (identifier) @_exports property: (property_identifier) @alias)
    right: (identifier) @name)) @ref.export
  (#eq? @_exports "exports"))
(program
  (expression_statement (assignment_expression
    left: (member_expression
      object: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
      property: (property_identifier) @alias)
    right: (identifier) @name)) @ref.export
  (#eq? @_module "module") (#eq? @_exports "exports"))
(program
  (expression_statement (assignment_expression
    left: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
    right: (object (pair key: (property_identifier) @alias value: (identifier) @name)))) @ref.export
  (#eq? @_module "module") (#eq? @_exports "exports"))

; CommonJS's default: what module.exports is set to, also through a chain
; (exports = module.exports = f, module.exports = exports = f). A function
; or class written there under a name is defined there too.
(assignment_expression
  left: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
  right: [
    (identifier) @name
    (function_expression name: (identifier) @name)
    (class name: (_) @name)
    (assignment_expression right: [
      (identifier) @name
      (function_expression name: (identifier) @name)
      (class name: (_) @name)
    ])
  ]
  (#eq? @_module "module") (#eq? @_exports "exports")) @ref.export
(assignment_expression
  left: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
  right: [
    (function_expression name: (identifier) @name)
    (assignment_expression right: (function_expression name: (identifier) @name))
  ]
  (#eq? @_module "module") (#eq? @_exports "exports")) @def.function
(assignment_expression
  left: (member_expression object: (identifier) @_module property: (property_identifier) @_exports)
  right: [
    (class name: (_) @name)
    (assignment_expression right: (class name: (_) @name))
  ]
  (#eq? @_module "module") (#eq? @_exports "exports")) @def.class
; module.exports = require('./lib/m') passes that module's value on, as
; export { default } from './lib/m' does (@passed: the name "default").
(assignment_expression
  left: (member_expression object: (identifier) @_module property: (property_identifier) @passed)
  right: (call_expression
    function: (identifier) @_require
    arguments: (arguments . (string (string_fragment) @qualifier) .))
  (#eq? @_module "module") (#eq? @passed "exports") (#eq? @_require "require")) @ref.import

; A module (import, export, CommonJS's exports): its top-level names are
; its own, not shared with the page's other scripts. Recorded once per file.
(import_statement "import" @name) @ref.module
(export_statement "export" @name) @ref.module
(member_expression object: (identifier) @name
  (#eq? @name "exports")) @ref.module
(member_expression object: (identifier) @name property: (property_identifier) @_exports
  (#eq? @name "module") (#eq? @_exports "exports")) @ref.module
