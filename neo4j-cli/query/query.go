// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

// Package query implements the `neo4j-cli query` command tree, which executes
// Cypher against a Neo4j database via the Bolt protocol.
package query

import (
	"github.com/spf13/cobra"

	"github.com/neo4j/cli/common/clicfg"
	"github.com/neo4j/cli/common/flags"
)

// NewCmd returns the `query` parent cobra command, with all persistent flags
// registered and the `:schema` subcommand mounted. The parent's RunE runs an
// ad-hoc Cypher statement against the connected Neo4j database.
func NewCmd(cfg *clicfg.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "query [cypher]",
		Short: "Run Cypher, inspect the database schema (:schema), and embed text against a Neo4j database via the Bolt protocol",
		Long: "Use the :schema subcommand to introspect labels, relationship types, and properties before writing Cypher — never guess the schema. " +
			"Run a Cypher statement against a Neo4j database via the Bolt " +
			"protocol. Cypher is taken from the positional argument, or from " +
			"stdin when no argument is provided and stdin is piped. " +
			"Use `--param NAME:embed=<text>` to inject an embedding vector inline " +
			"(text is sent to the configured embedding provider, the resulting vector " +
			"is bound to $NAME for both EXPLAIN preflight and the real run). " +
			"The sibling `query :embed [text]` leaf computes a vector standalone " +
			"without opening a Bolt connection. " +
			"Write operations require `--rw`; without `--rw`, an EXPLAIN preflight " +
			"runs first and statements classified as writes are blocked. " +
			"Pass `--output-image <path>` to render the result as a PNG via the " +
			"`nvl-cli` binary (https://github.com/neo-technology/nvl-cli) instead " +
			"of printing rows; `--show` auto-detects a terminal image viewer " +
			"(imgcat/wezterm/kitten/chafa/viu/timg) and previews inline, and " +
			"`--show-with \"<cmd>\"` pipes the PNG to an explicit viewer command.",
		Example: `# Introspect the schema before writing Cypher (always do this first)
neo4j-cli query :schema --format toon

# Run inline Cypher (read-only — no --rw needed)
neo4j-cli query "MATCH (n) RETURN count(n) AS n" --format json

# Pipe Cypher from stdin
echo "MATCH (n) RETURN n LIMIT 5" | neo4j-cli query --format json

# Pass typed parameters with --param (repeatable; JSON values are auto-typed)
neo4j-cli query "MATCH (p:Person {name: $name}) RETURN p" --param name=Alice --format json

# Embed text inline as a vector parameter via the :embed modifier
neo4j-cli query "CALL db.index.vector.queryNodes('idx', 5, $v) YIELD node RETURN node" --param v:embed="hello world" --format json

# Write Cypher requires --rw (opt-in)
neo4j-cli query "CREATE (n:Person {name: \"Alice\"}) RETURN n" --rw --format json

# Render the result as a PNG file (requires nvl-cli on PATH)
neo4j-cli query "MATCH (n)-[r]->(m) RETURN n, r, m LIMIT 50" --output-image=graph.png

# Preview inline in an image-capable terminal (auto-detects iTerm/Kitty/WezTerm/Ghostty)
neo4j-cli query "MATCH (n)-[r]->(m) RETURN n, r, m LIMIT 50" --show

# Save AND preview with a specific viewer command
neo4j-cli query "MATCH (n)-[r]->(m) RETURN n, r, m LIMIT 50" --output-image=graph.png --show-with "chafa -s 80x40"`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runQuery(cmd, args, cfg)
		},
	}

	cmd.PersistentFlags().String("uri", "", "Neo4j Bolt URI [env: NEO4J_URI]. http://<host>[:p][/...] is auto-rewritten to neo4j://<host>:7687; https://<host>[:p][/...] is auto-rewritten to neo4j+s://<host>:7687. (default \"neo4j://localhost:7687\")")
	cmd.PersistentFlags().StringP("username", "u", "", "Neo4j username [env: NEO4J_USERNAME] (default \"neo4j\")")
	cmd.PersistentFlags().StringP("password", "p", "", "Neo4j password [env: NEO4J_PASSWORD]; prompted on TTY if unset")
	cmd.PersistentFlags().StringP("database", "d", "", "Target database name [env: NEO4J_DATABASE] (default \"neo4j\")")
	cmd.PersistentFlags().String("env", "", "Path to a .env file (auto-discovered by walking up from cwd if unset)")
	cmd.PersistentFlags().StringArray("param", nil, "Query parameter as key=value (repeatable); JSON-typed when value parses as JSON, otherwise treated as a string. Use `key:embed=<text>` to embed text via the configured provider and bind the resulting vector to $key (see `query :embed`).")
	cmd.PersistentFlags().Int("max-rows", 100, "Maximum rows to print (0 = unlimited); when capped, prints a stderr warning and sets truncated=true in JSON")
	cmd.PersistentFlags().Int("truncate-arrays-over", 100, "Recursively truncate any array longer than N inside row values (0 = off); rendered as [\"<truncated: K items>\"]")
	cmd.PersistentFlags().StringP("credential", "c", "", "Name of a stored dbms credential to use for the connection (see 'neo4j-cli credential dbms list')")

	cmd.PersistentFlags().String("embed-credential", "", "Name of a stored embed credential to seed embedding config (see 'neo4j-cli credential embed list')")
	cmd.PersistentFlags().String("embed-provider", "", "Embedding provider: openai | ollama | huggingface [env: NEO4J_EMBED_PROVIDER]")
	cmd.PersistentFlags().String("embed-model", "", "Embedding model name [env: NEO4J_EMBED_MODEL]")
	cmd.PersistentFlags().String("embed-base-url", "", "Embedding provider base URL [env: NEO4J_EMBED_BASE_URL]")
	cmd.PersistentFlags().Int("embed-dimensions", 0, "Embedding output dimensions (provider-dependent; ignored by Ollama) [env: NEO4J_EMBED_DIMENSIONS]")

	cmd.PersistentFlags().String("output-image", "",
		"Render the result as a PNG via the 'nvl-cli' binary instead of printing rows. "+
			"Bare flag writes to ./graph.png; supply a path with `=` to override (e.g. --output-image=foo.png). "+
			"Requires 'nvl-cli' on PATH (https://github.com/neo-technology/nvl-cli).")
	// NoOptDefVal lets users pass either `--output-image` (defaults to graph.png)
	// or `--output-image foo.png` interchangeably.
	cmd.PersistentFlags().Lookup("output-image").NoOptDefVal = "graph.png"
	cmd.PersistentFlags().Bool("show", false,
		"After rendering, pipe the PNG to an auto-detected terminal image viewer "+
			"(imgcat / wezterm / kitten / chafa / viu / timg). "+
			"Override the auto-detection via $NEO4J_CLI_IMAGE_VIEWER. Requires a TTY.")
	cmd.PersistentFlags().String("show-with", "",
		"After rendering, pipe the PNG to the given shell command (e.g. \"chafa -s 80x40\"). "+
			"Overrides --show. Requires a TTY.")

	flags.RegisterOutputFlag(cmd, cfg)

	cmd.AddCommand(newSchemaCmd(cfg))
	cmd.AddCommand(newEmbedCmd(cfg))

	return cmd
}
