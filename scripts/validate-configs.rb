#!/usr/bin/env ruby
# Syntax-check deployment YAML and JSON without relying on host PyYAML.

require 'json'
require 'yaml'

yaml_paths = Dir.glob('deploy/**/*.{yaml,yml}') + ['render.yaml']
json_paths = Dir.glob('deploy/**/*.json') + ['railway.json']
paths = (yaml_paths + json_paths).uniq.sort.select { |path| File.file?(path) }
abort 'no deployment configuration files found' if paths.empty?

paths.each do |path|
  if File.extname(path) == '.json'
    JSON.parse(File.read(path))
  else
    YAML.parse_file(path)
  end
rescue StandardError => error
  warn "FAIL #{path}: #{error.class}: #{error.message}"
  exit 1
end

puts "PASS deployment configuration syntax: #{paths.length} YAML/JSON files"
