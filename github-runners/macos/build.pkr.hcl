packer {
  required_plugins {
    tart = {
      version = ">= 1.21.0"
      source  = "github.com/cirruslabs/tart"
    }
  }
}

variable "macos_version" {
  description = "macOS version codename (e.g. sequoia, sonoma)"
  default     = "sequoia"
}

variable "vm_name" {
  description = "Name of the resulting VM image"
  default     = "macos-ci"
}

variable "cpu_count" {
  default = 4
}

variable "memory_gb" {
  default = 8
}

variable "disk_size_gb" {
  default = 70
}

variable "ssh_public_key" {
  description = "SSH public key to add to authorized_keys for passwordless access"
  type        = string
  default     = ""
}

variable "pull_concurrency" {
  description = "Number of layers to pull concurrently when downloading the base image"
  type        = number
  default     = 4
}

# Base image from cirruslabs — minimal macOS with Homebrew and dev tools, no Xcode.
# Command Line Tools (macOS SDK + clang) are installed by 00-clt.sh.
# This is significantly smaller than the xcode variant (~50 GB vs ~140 GB disk).
# See https://github.com/cirruslabs/macos-image-templates for available tags.
source "tart-cli" "macos" {
  vm_base_name     = "ghcr.io/cirruslabs/macos-${var.macos_version}-base:latest"
  vm_name          = var.vm_name
  cpu_count        = var.cpu_count
  memory_gb        = var.memory_gb
  disk_size_gb     = var.disk_size_gb
  pull_concurrency = var.pull_concurrency
  ssh_username     = "admin"
  ssh_password     = "admin"
  ssh_timeout      = "120s"

  # Run the build VM without a graphical console (tart run --no-graphics).
  headless = true
}

build {
  sources = ["source.tart-cli.macos"]

  provisioner "shell" {
    script = "scripts/00-clt.sh"
  }

  provisioner "shell" {
    script = "scripts/01-homebrew.sh"
  }

  provisioner "shell" {
    script = "scripts/02-bash.sh"
  }

  provisioner "shell" {
    script = "../scripts/go.sh"
  }

  provisioner "shell" {
    script = "../scripts/github-runner.sh"
  }

  provisioner "shell" {
    script = "../scripts/github-runner-service.sh"
  }

  provisioner "shell" {
    script = "../scripts/ssh-keys.sh"
    environment_vars = [
      "SSH_PUBLIC_KEY=${var.ssh_public_key}"
    ]
  }

  provisioner "shell" {
    script = "../scripts/mkcert.sh"
  }

  provisioner "shell" {
    script = "../scripts/hosts.sh"
  }

  provisioner "shell" {
    script = "../scripts/chrome-for-testing.sh"
  }

  provisioner "shell" {
    script = "../scripts/pebble-minica.sh"
  }

  provisioner "shell" {
    script = "../scripts/cosign.sh"
  }

  provisioner "file" {
    source      = "../bio-regression/environment.yml"
    destination = "/tmp/bio-regression-environment.yml"
  }

  provisioner "file" {
    source      = "../bio-regression/fix-env.sh"
    destination = "/tmp/bio-regression-fix-env.sh"
  }

  provisioner "shell" {
    script = "../scripts/bio-tools.sh"
  }

  provisioner "shell" {
    script = "../scripts/webproxy-tools.sh"
  }

  provisioner "shell" {
    script = "scripts/10-npm.sh"
  }

  provisioner "shell" {
    script = "scripts/11-tart.sh"
  }

  provisioner "shell" {
    script = "scripts/13-spotlight.sh"
  }

  #provisioner "shell" {
  #  script = "scripts/12-docker.sh"
  #}
}
