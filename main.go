package main

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"ps2-mem-reader/ps2mc"

	"github.com/spf13/cobra"
)

const defaultMCPath = `C:\Users\sebas\Documents\ExternalHD\Mcd001.ps2`

var mcPath string

func main() {
	root := &cobra.Command{
		Use:   "ps2mc",
		Short: "PS2 Memory Card reader",
		Long:  "Read, list and extract saves from a PS2 memory card image (.ps2 file).",
	}

	root.PersistentFlags().StringVarP(&mcPath, "file", "f", defaultMCPath, "Path to the .ps2 memory card image")

	root.AddCommand(
		cmdInfo(),
		cmdList(),
		cmdTree(),
		cmdExtract(),
		cmdDump(),
		cmdHexDump(),
	)

	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

// openMC is a helper that opens the memory card and handles errors.
func openMC() (*ps2mc.MemCard, error) {
	mc, err := ps2mc.Open(mcPath)
	if err != nil {
		return nil, fmt.Errorf("could not open memory card %q: %w", mcPath, err)
	}
	return mc, nil
}

// ─── info ────────────────────────────────────────────────────────────────────

func cmdInfo() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Print memory card header / superblock info",
		RunE: func(cmd *cobra.Command, args []string) error {
			mc, err := openMC()
			if err != nil {
				return err
			}
			defer mc.Close()

			sb := mc.SB
			magic := strings.TrimRight(string(sb.Magic[:]), "\x00 ")
			version := strings.TrimRight(string(sb.Version[:]), "\x00 ")

			fmt.Printf("Magic        : %s\n", magic)
			fmt.Printf("Version      : %s\n", version)
			fmt.Printf("Page size    : %d bytes\n", sb.PageLen)
			fmt.Printf("Pages/cluster: %d  →  cluster = %d bytes\n", sb.PagesPerCluster, sb.ClusterSize())
			fmt.Printf("Pages/block  : %d  →  block   = %d bytes\n", sb.PagesPerBlock, uint32(sb.PagesPerBlock)*uint32(sb.PageLen))
			fmt.Printf("Total clusters     : %d\n", sb.ClustersPerCard)
			fmt.Printf("Alloc offset       : %d\n", sb.AllocOffset)
			fmt.Printf("Alloc end          : %d\n", sb.AllocEnd)
			fmt.Printf("Allocatable        : %d clusters  (%.1f KB, absolute %d..%d)\n",
				sb.AllocEnd,
				float64(sb.AllocEnd*sb.ClusterSize())/1024,
				sb.AllocOffset, sb.AllocOffset+sb.AllocEnd-1)
			fmt.Printf("Root dir cluster   : %d\n", sb.RootDirCluster)
			fmt.Printf("Backup block 1     : %d\n", sb.BackupBlock1)
			fmt.Printf("Backup block 2     : %d\n", sb.BackupBlock2)
			fmt.Printf("Card type          : %d\n", sb.CardType)
			fmt.Printf("Card flags         : 0x%02X\n", sb.CardFlags)

			// IFC list (non-empty, non-zero entries only)
			fmt.Print("IFC list           :")
			for i, v := range sb.IFCList {
				if v != 0xFFFFFFFF && v != 0 {
					fmt.Printf(" [%d]=%d", i, v)
				}
			}
			fmt.Println()

			// Image format detection
			spare := mc.SpareSize
			if spare > 0 {
				fmt.Printf("Image format       : raw with spare area (%d+%d bytes/page)\n", sb.PageLen, spare)
			} else {
				fmt.Printf("Image format       : stripped (no spare area, %d bytes/page)\n", sb.PageLen)
			}
			return nil
		},
	}
}

// ─── list ────────────────────────────────────────────────────────────────────

func cmdList() *cobra.Command {
	var showHidden bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all save game directories on the card",
		RunE: func(cmd *cobra.Command, args []string) error {
			mc, err := openMC()
			if err != nil {
				return err
			}
			defer mc.Close()

			entries, err := mc.ListRootDir()
			if err != nil {
				return err
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "MODE\tCLUSTER\tSIZE\tMODIFIED\tNAME")
			fmt.Fprintln(w, "----\t-------\t----\t--------\t----")

			saves := 0
			for _, e := range entries {
				if !e.Exists() {
					continue
				}
				name := e.NameStr()
				if name == "." || name == ".." {
					continue
				}
				if e.IsHidden() && !showHidden {
					continue
				}
				fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\n",
					e.ModeString(), e.Cluster, e.Length,
					e.Modified.String(), name)
				saves++
			}
			w.Flush()
			fmt.Printf("\n%d save(s) found.\n", saves)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&showHidden, "all", "a", false, "Include hidden entries")
	return cmd
}

// ─── tree ────────────────────────────────────────────────────────────────────

func cmdTree() *cobra.Command {
	return &cobra.Command{
		Use:   "tree",
		Short: "Show full directory tree of the memory card",
		RunE: func(cmd *cobra.Command, args []string) error {
			mc, err := openMC()
			if err != nil {
				return err
			}
			defer mc.Close()

			rootEntries, err := mc.ListRootDir()
			if err != nil {
				return err
			}

			// Filter to visible, real entries
			var visible []*ps2mc.DirEntry
			for _, e := range rootEntries {
				if !e.Exists() {
					continue
				}
				n := e.NameStr()
				if n == "." || n == ".." {
					continue
				}
				visible = append(visible, e)
			}

			fmt.Println("/")
			for i, e := range visible {
				isLast := i == len(visible)-1
				branch := "├──"
				pipe := "│"
				if isLast {
					branch = "└──"
					pipe = " "
				}
				name := e.NameStr()

				if e.IsDirectory() {
					fmt.Printf("%s %s/\n", branch, name)
					sub, err := mc.ListSubDir(e)
					if err != nil {
						fmt.Printf("%s   └── [error: %v]\n", pipe, err)
						continue
					}
					// Filter subdirectory entries
					var subVisible []*ps2mc.DirEntry
					for _, f := range sub {
						if !f.Exists() {
							continue
						}
						fn := f.NameStr()
						if fn == "." || fn == ".." {
							continue
						}
						subVisible = append(subVisible, f)
					}
					for j, f := range subVisible {
						isSubLast := j == len(subVisible)-1
						subBranch := pipe + "   ├──"
						if isSubLast {
							subBranch = pipe + "   └──"
						}
						fn := f.NameStr()
						if f.IsDirectory() {
							fmt.Printf("%s %s/\n", subBranch, fn)
						} else {
							fmt.Printf("%s %s (%d bytes)\n", subBranch, fn, f.Length)
						}
					}
				} else {
					fmt.Printf("%s %s (%d bytes)\n", branch, name, e.Length)
				}
			}
			return nil
		},
	}
}

// ─── extract ─────────────────────────────────────────────────────────────────

func cmdExtract() *cobra.Command {
	return &cobra.Command{
		Use:   "extract <save-name> <output-dir>",
		Short: "Extract all files from a save game directory",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			saveName := args[0]
			outDir := args[1]

			mc, err := openMC()
			if err != nil {
				return err
			}
			defer mc.Close()

			entries, err := mc.ListRootDir()
			if err != nil {
				return err
			}

			// Find the requested save directory
			var saveDir *ps2mc.DirEntry
			for _, e := range entries {
				if e.Exists() && e.NameStr() == saveName {
					saveDir = e
					break
				}
			}
			if saveDir == nil {
				return fmt.Errorf("save %q not found", saveName)
			}
			if !saveDir.IsDirectory() {
				return fmt.Errorf("%q is not a directory", saveName)
			}

			// Create output directory
			destDir := filepath.Join(outDir, saveName)
			if err := os.MkdirAll(destDir, 0755); err != nil {
				return fmt.Errorf("create output dir: %w", err)
			}

			// List files in save directory
			subEntries, err := mc.ListSubDir(saveDir)
			if err != nil {
				return err
			}

			extracted := 0
			for _, f := range subEntries {
				if !f.Exists() || !f.IsFile() {
					continue
				}
				fname := f.NameStr()
				data, err := mc.ReadFile(f)
				if err != nil {
					fmt.Fprintf(os.Stderr, "  warn: skipping %s: %v\n", fname, err)
					continue
				}
				destPath := filepath.Join(destDir, fname)
				if err := os.WriteFile(destPath, data, 0644); err != nil {
					return fmt.Errorf("write %s: %w", destPath, err)
				}
				fmt.Printf("  extracted: %s (%d bytes)\n", fname, len(data))
				extracted++
			}
			fmt.Printf("\n%d file(s) extracted to %s\n", extracted, destDir)
			return nil
		},
	}
}

// ─── dump ────────────────────────────────────────────────────────────────────

func cmdDump() *cobra.Command {
	return &cobra.Command{
		Use:   "dump <save-name> <filename>",
		Short: "Print raw bytes of a file inside a save game (hex + ASCII)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			saveName := args[0]
			fileName := args[1]

			mc, err := openMC()
			if err != nil {
				return err
			}
			defer mc.Close()

			data, err := readFileFromSave(mc, saveName, fileName)
			if err != nil {
				return err
			}

			fmt.Printf("File: %s/%s  (%d bytes)\n\n", saveName, fileName, len(data))
			printHexDump(data)
			return nil
		},
	}
}

// ─── hexdump (alias for dump with cleaner name) ───────────────────────────────

func cmdHexDump() *cobra.Command {
	return &cobra.Command{
		Use:    "hexdump <save-name> <filename>",
		Short:  "Alias for dump",
		Hidden: true,
		Args:   cobra.ExactArgs(2),
		RunE:   cmdDump().RunE,
	}
}

// ─── helpers ─────────────────────────────────────────────────────────────────

func readFileFromSave(mc *ps2mc.MemCard, saveName, fileName string) ([]byte, error) {
	rootEntries, err := mc.ListRootDir()
	if err != nil {
		return nil, err
	}

	var saveDir *ps2mc.DirEntry
	for _, e := range rootEntries {
		if e.Exists() && e.NameStr() == saveName {
			saveDir = e
			break
		}
	}
	if saveDir == nil {
		return nil, fmt.Errorf("save %q not found", saveName)
	}

	subEntries, err := mc.ListSubDir(saveDir)
	if err != nil {
		return nil, err
	}

	for _, f := range subEntries {
		if f.Exists() && f.IsFile() && f.NameStr() == fileName {
			return mc.ReadFile(f)
		}
	}
	return nil, fmt.Errorf("file %q not found in save %q", fileName, saveName)
}

// printHexDump prints a classic hex+ASCII dump (16 bytes per line).
func printHexDump(data []byte) {
	const width = 16
	for i := 0; i < len(data); i += width {
		end := i + width
		if end > len(data) {
			end = len(data)
		}
		chunk := data[i:end]

		// Offset
		fmt.Printf("%08X  ", i)

		// Hex bytes (two groups of 8)
		hexStr := hex.EncodeToString(chunk)
		for j := 0; j < width*2; j += 2 {
			if j == width { // space between groups
				fmt.Print(" ")
			}
			if j/2 < len(chunk) {
				fmt.Printf("%s ", hexStr[j:j+2])
			} else {
				fmt.Print("   ")
			}
		}

		// ASCII
		fmt.Print(" |")
		for _, b := range chunk {
			if b >= 32 && b < 127 {
				fmt.Printf("%c", b)
			} else {
				fmt.Print(".")
			}
		}
		// Pad if last line is short
		for j := len(chunk); j < width; j++ {
			fmt.Print(" ")
		}
		fmt.Println("|")
	}
}
