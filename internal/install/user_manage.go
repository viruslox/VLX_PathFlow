package install

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var validUsernamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

func validateUsername(name string) error {
	if !validUsernamePattern.MatchString(name) {
		return fmt.Errorf("invalid Linux username %q (expected lowercase letters/digits/_/-)", name)
	}
	return nil
}

type SysUser struct {
	Name  string
	UID   int
	Shell string
}

func getNonPrivilegedUsers() []SysUser {
	content, err := os.ReadFile("/etc/passwd")
	if err != nil {
		log.Printf("Warning: Failed to read /etc/passwd: %v", err)
		return nil
	}

	var users []SysUser
	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		parts := strings.Split(line, ":")
		if len(parts) >= 7 {
			uid, err := strconv.Atoi(parts[2])
			if err == nil && uid >= 1000 {
				shell := parts[6]
				if shell == "/bin/bash" || shell == "/bin/zsh" {
					users = append(users, SysUser{
						Name:  parts[0],
						UID:   uid,
						Shell: shell,
					})
				}
			}
		}
	}
	return users
}

func promptAndManageUser() (string, error) {
	fmt.Println("\n--- User Configuration ---")
	fmt.Println("VLX_PathFlow runs as a dedicated unprivileged user.")
	fmt.Println("You can create a dedicated user (default: pathflow) or reuse an existing one.")

	existingUsers := getNonPrivilegedUsers()
	if len(existingUsers) > 0 {
		fmt.Println("Existing non-privileged users:")
		for i, u := range existingUsers {
			fmt.Printf("  %d. %s (uid: %d, shell: %s)\n", i+1, u.Name, u.UID, u.Shell)
		}
	}

	reader := bufio.NewReader(os.Stdin)
	fmt.Print("Enter username to use [pathflow]: ")
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("failed to read input: %w", err)
	}

	chosenUser := strings.TrimSpace(input)
	if chosenUser == "" {
		chosenUser = "pathflow"
	}
	if err := validateUsername(chosenUser); err != nil {
		return "", err
	}

	userExists := false
	for _, u := range existingUsers {
		if u.Name == chosenUser {
			userExists = true
			break
		}
	}

	if !userExists {
		if err := exec.Command("id", "-u", chosenUser).Run(); err == nil {
			userExists = true
		}
	}

	if userExists {
		fmt.Printf("Using existing user: %s\n", chosenUser)
	} else {
		fmt.Printf("User '%s' does not exist. Creating dedicated user...\n", chosenUser)
		cmd := exec.Command("useradd", "-r", "-m", "-s", "/bin/bash", chosenUser)
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("failed to create user %s: %w", chosenUser, err)
		}
		fmt.Printf("Successfully created user: %s\n", chosenUser)
	}

	return chosenUser, nil
}
