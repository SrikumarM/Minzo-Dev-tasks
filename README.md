# Machine tasks

Plugin tasks that set up the machine the agent runs on: packages, services, files, users, the registry, the firewall, disks, IIS, containers and more. Each one is a Go program packed as a plugin bundle ([docs/plugin-sdk.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/plugin-sdk.md)) and imported like any other plugin task. They act on the agent's own machine, and the Docker, Kubernetes and Helm tasks also on the Docker daemon or cluster their inputs name. There is no SSH or WinRM: to change a machine, run an agent on it.

The server and the agent that run these tasks live in [Minzo-Dev](https://github.com/SrikumarM/Minzo-Dev); this repository holds only the tasks.

## Documentation

- [YAML reference](docs/yaml-reference.md): how a pipeline step uses these tasks, every input type, outputs in later steps and jobs, `changed` and `checkOnly`, secrets, platforms, versions, and importing and deleting tasks, with a worked pipeline.
- [Task reference](docs/tasks/README.md): one page per task with every input, its type, default and allowed values, every output, examples and notes. Each task name in the tables below links to its page.

There are 204 tasks: `Play*` helpers and `Docker*`, `Kube*` and `Helm*` tasks for containers and clusters, which run on both systems, `Linux*` tasks, `Win*` tasks, and `WinIis*` tasks for IIS.

## Helpers for both systems

These change nothing on the machine. They print, check, wait or set variables, so a pipeline can do what a configuration script does between its real steps.

| Task | Runs on | What it does |
|---|---|---|
| [`PlayAssert@1`](docs/tasks/PlayAssert.md) | linux-x64, windows-x64 | Check that every condition holds, written as template expressions over the job's variables, and fail the step when one does not, changing nothing. |
| [`PlayDebug@1`](docs/tasks/PlayDebug.md) | linux-x64, windows-x64 | Print a message, or the value of one variable, to the step log when the run's verbosity is high enough, changing nothing. |
| [`PlayFail@1`](docs/tasks/PlayFail.md) | linux-x64, windows-x64 | Fail the step with a message, changing nothing; give the step a condition to fail the job only in some cases. |
| [`PlayIncludeVars@1`](docs/tasks/PlayIncludeVars.md) | linux-x64, windows-x64 | Read a YAML or JSON file, or a folder of them, and set each top-level key as a variable of the job and an output of the step, changing nothing on the machine. |
| [`PlayPause@1`](docs/tasks/PlayPause.md) | linux-x64, windows-x64 | Wait a set number of seconds or minutes on the agent, changing nothing; for a wait that needs no agent or a person's answer, use Wait, ManualPause or ManualApproval in a server job. |
| [`PlayPing@1`](docs/tasks/PlayPing.md) | linux-x64, windows-x64 | Check that a task can run on the agent's machine, Linux or Windows, by setting the output ping to the data given, changing nothing. The data crash fails the step on purpose, to test what a pipeline does when a step fails. |
| [`PlaySetFact@1`](docs/tasks/PlaySetFact.md) | linux-x64, windows-x64 | Set variables from name and value pairs, for later steps of the job as $(name) and for later jobs as output variables of the step, changing nothing on the machine. |

## Linux

| Task | Runs on | What it does |
|---|---|---|
| [`LinuxAlternatives@1`](docs/tasks/LinuxAlternatives.md) | linux-x64 | Pick which program an alternatives group such as java or editor points to, adding or removing an alternative, changing only what differs. |
| [`LinuxApt@1`](docs/tasks/LinuxApt.md) | linux-x64 | Install, remove, upgrade or clean up Debian and Ubuntu packages on the agent's machine with apt-get, changing only what differs. |
| [`LinuxAptKey@1`](docs/tasks/LinuxAptKey.md) | linux-x64 | Add or remove an OpenPGP key that apt trusts, written with gpg into a keyring file, changing only what differs. |
| [`LinuxAptRepository@1`](docs/tasks/LinuxAptRepository.md) | linux-x64 | Add, enable or remove a one-line apt source entry in /etc/apt/sources.list or sources.list.d, then update the package cache when it changed. |
| [`LinuxArchive@1`](docs/tasks/LinuxArchive.md) | linux-x64 | Make a .tar.gz, .tgz, .tar or .zip archive of files and folders on the agent's machine, written again only when its content would differ. |
| [`LinuxAssemble@1`](docs/tasks/LinuxAssemble.md) | linux-x64 | Join the fragment files of a folder, in name order, into one file on the agent's machine, written only when the result differs. |
| [`LinuxAuthorizedKey@1`](docs/tasks/LinuxAuthorizedKey.md) | linux-x64 | Add SSH public keys to a user's authorized_keys file, or remove them. |
| [`LinuxBlockInFile@1`](docs/tasks/LinuxBlockInFile.md) | linux-x64 | Keep one block of lines between two marker lines in a text file, or remove it. |
| [`LinuxCommand@1`](docs/tasks/LinuxCommand.md) | linux-x64 | Run one program with its arguments on the agent's machine, with no shell, unless a creates or removes path says it already ran. |
| [`LinuxCopy@1`](docs/tasks/LinuxCopy.md) | linux-x64 | Copy a file, a folder or given text to a path on the agent's machine, with the wanted owner, group, mode and attributes, writing only files whose content differs. |
| [`LinuxCron@1`](docs/tasks/LinuxCron.md) | linux-x64 | Keep one named cron job or cron variable in a user's crontab or in a file under /etc/cron.d, or remove it. |
| [`LinuxDeb822Repository@1`](docs/tasks/LinuxDeb822Repository.md) | linux-x64 | Add or remove an apt repository as a deb822 .sources file in /etc/apt/sources.list.d, with its signing key, rewriting the file only when it differs. |
| [`LinuxDebconf@1`](docs/tasks/LinuxDebconf.md) | linux-x64 | Read a package's debconf answers, or preseed one answer, changing it only when it differs. |
| [`LinuxDnf@1`](docs/tasks/LinuxDnf.md) | linux-x64 | Install, upgrade or remove packages, groups, module streams and .rpm files with dnf, changing only what differs. |
| [`LinuxDnf5@1`](docs/tasks/LinuxDnf5.md) | linux-x64 | Install, upgrade or remove packages, groups and .rpm files with dnf5, changing only what differs. |
| [`LinuxDpkgSelections@1`](docs/tasks/LinuxDpkgSelections.md) | linux-x64 | Set what dpkg should do with a package (install, hold, deinstall or purge), changing it only when it differs. |
| [`LinuxExpect@1`](docs/tasks/LinuxExpect.md) | linux-x64 | Run a command on a terminal and type the answers to the questions it asks, such as passwords or confirmations. |
| [`LinuxFacts@1`](docs/tasks/LinuxFacts.md) | linux-x64 | Gather facts about the agent's machine (distribution, kernel, hardware, mounts, network, virtualization, users and local fact files) into a JSON result and output variables, changing nothing. |
| [`LinuxFetch@1`](docs/tasks/LinuxFetch.md) | linux-x64 | Copy a file from the agent's machine into the job's artifact staging folder, checked by its SHA-1, for a later step to publish. |
| [`LinuxFile@1`](docs/tasks/LinuxFile.md) | linux-x64 | Make sure a path is a file, folder, symbolic or hard link, or is gone, with the wanted owner, group, mode, times, attributes and SELinux context. |
| [`LinuxFilesystem@1`](docs/tasks/LinuxFilesystem.md) | linux-x64 | Create a filesystem on a block device or image file, refusing a device that is mounted, in use, or holds other data unless told to overwrite it. |
| [`LinuxFind@1`](docs/tasks/LinuxFind.md) | linux-x64 | List the files, folders or links under folders on the agent's machine that match names, age, size, mode or content, changing nothing. |
| [`LinuxFirewall@1`](docs/tasks/LinuxFirewall.md) | linux-x64 | Open or close a port or a service in firewalld or ufw on the agent's machine, changing only what differs. |
| [`LinuxGetUrl@1`](docs/tasks/LinuxGetUrl.md) | linux-x64 | Download a file over HTTP or HTTPS to the agent's machine when it is missing or differs, checked against a checksum if one is given. |
| [`LinuxGetent@1`](docs/tasks/LinuxGetent.md) | linux-x64 | Look up entries of a name service database (users, groups, hosts and others) on the agent's machine with getent, changing nothing. |
| [`LinuxGit@1`](docs/tasks/LinuxGit.md) | linux-x64 | Clone a git repo on the agent's machine, or bring an existing clone to a branch, tag or commit, changing only what differs. |
| [`LinuxGroup@1`](docs/tasks/LinuxGroup.md) | linux-x64 | Create, change the id of, or remove a local group on the agent's machine, changing only what differs. |
| [`LinuxHostname@1`](docs/tasks/LinuxHostname.md) | linux-x64 | Set the host name of the agent's machine in /etc/hostname and the kernel, changing only what differs. |
| [`LinuxIptables@1`](docs/tasks/LinuxIptables.md) | linux-x64 | Add or remove one iptables or ip6tables rule, or flush a chain, set a chain's policy or create and delete a chain, changing only what differs. |
| [`LinuxKnownHosts@1`](docs/tasks/LinuxKnownHosts.md) | linux-x64 | Add a host's public key to a known_hosts file, or remove every key of a host, so ssh can trust it without asking. |
| [`LinuxLimits@1`](docs/tasks/LinuxLimits.md) | linux-x64 | Keep one pam_limits entry, such as the open file limit of a user, in a limits file. |
| [`LinuxLineInFile@1`](docs/tasks/LinuxLineInFile.md) | linux-x64 | Make sure one line is in a text file, or is not, replacing or removing the lines a regular expression finds. |
| [`LinuxLocale@1`](docs/tasks/LinuxLocale.md) | linux-x64 | Generate or remove a locale on the agent's machine and optionally make it the system default, changing only what differs. |
| [`LinuxModprobe@1`](docs/tasks/LinuxModprobe.md) | linux-x64 | Load or unload a kernel module on the agent's machine and, if asked, load it at every boot with its options. |
| [`LinuxMount@1`](docs/tasks/LinuxMount.md) | linux-x64 | Mount or unmount a file system on the agent's machine and keep its /etc/fstab line, changing only what differs. |
| [`LinuxMountFacts@1`](docs/tasks/LinuxMountFacts.md) | linux-x64 | Read the mounted and configured file systems of the agent's machine, with their device, type, options, size and use, changing nothing. |
| [`LinuxPackage@1`](docs/tasks/LinuxPackage.md) | linux-x64 | Install, remove or upgrade packages on the agent's machine with apt-get, dnf, yum, zypper or apk, changing only what differs. |
| [`LinuxPackageFacts@1`](docs/tasks/LinuxPackageFacts.md) | linux-x64 | List the packages installed on the agent's machine, with their versions and architectures, from its package manager, changing nothing. |
| [`LinuxPackageRepo@1`](docs/tasks/LinuxPackageRepo.md) | linux-x64 | Add or remove a package repository on the agent's machine for apt, dnf, yum or zypper, rewriting its file only when it differs. |
| [`LinuxPip@1`](docs/tasks/LinuxPip.md) | linux-x64 | Install, remove or upgrade Python packages with pip on the agent's machine, system-wide or in a virtualenv, changing only what differs. |
| [`LinuxReboot@1`](docs/tasks/LinuxReboot.md) | linux-x64 | Ask the agent to restart its Linux machine after the job ends and its result is sent; put the checks that need the restarted machine in a later job on the same agent. |
| [`LinuxReplace@1`](docs/tasks/LinuxReplace.md) | linux-x64 | Replace every match of a regular expression in a text file, writing the file only when its text changes. |
| [`LinuxRpmKey@1`](docs/tasks/LinuxRpmKey.md) | linux-x64 | Import an OpenPGP key into the rpm database, or remove one, changing only what differs. |
| [`LinuxScript@1`](docs/tasks/LinuxScript.md) | linux-x64 | Run a script file from the repository, or an absolute path, with its arguments on the agent's machine, unless a creates or removes path says it already ran. |
| [`LinuxSelinux@1`](docs/tasks/LinuxSelinux.md) | linux-x64 | Set the SELinux mode, policy and booleans on the agent's machine, changing only what differs. |
| [`LinuxService@1`](docs/tasks/LinuxService.md) | linux-x64 | Start, stop, restart, reload, enable or disable a systemd unit on the agent's machine, changing only what differs. |
| [`LinuxServiceFacts@1`](docs/tasks/LinuxServiceFacts.md) | linux-x64 | List every service on the agent's machine with its state, start setting and service manager (systemd, OpenRC, Upstart or SysV init), changing nothing. |
| [`LinuxShell@1`](docs/tasks/LinuxShell.md) | linux-x64 | Run shell commands with /bin/sh (or another shell) on the agent's machine, unless a creates or removes path says they already ran. |
| [`LinuxSlurp@1`](docs/tasks/LinuxSlurp.md) | linux-x64 | Read a small file on the agent's machine into an output variable as base64, changing nothing. |
| [`LinuxSnap@1`](docs/tasks/LinuxSnap.md) | linux-x64 | Install, remove or refresh snap packages on the agent's machine, changing only what differs. |
| [`LinuxStat@1`](docs/tasks/LinuxStat.md) | linux-x64 | Read the type, size, owner, mode, time and optional checksum, content type, attributes and SELinux label of a path on the agent's machine into output variables, changing nothing. |
| [`LinuxSubversion@1`](docs/tasks/LinuxSubversion.md) | linux-x64 | Check out, update, switch or export a Subversion repo on the agent's machine, changing only what differs. |
| [`LinuxSudoers@1`](docs/tasks/LinuxSudoers.md) | linux-x64 | Keep one sudo rule file in /etc/sudoers.d, checked with visudo before it goes in place, or remove it. |
| [`LinuxSysctl@1`](docs/tasks/LinuxSysctl.md) | linux-x64 | Set a kernel parameter now and keep it across restarts in a sysctl file, or remove it from that file. |
| [`LinuxSystemd@1`](docs/tasks/LinuxSystemd.md) | linux-x64 | Start, stop, restart, reload, enable, disable, mask or unmask a systemd unit of the system or user manager, changing only what differs, and report the unit's state. |
| [`LinuxSysvinit@1`](docs/tasks/LinuxSysvinit.md) | linux-x64 | Start, stop, restart or reload a service with an /etc/init.d script, and turn its start at boot on or off per runlevel, changing only what differs. |
| [`LinuxTempfile@1`](docs/tasks/LinuxTempfile.md) | linux-x64 | Create a new, uniquely named temporary file or folder on the agent's machine and give its path to later steps. |
| [`LinuxTemplate@1`](docs/tasks/LinuxTemplate.md) | linux-x64 | Render a Jinja2-style template file with the job's variables and write the result to a file, only when its content differs. |
| [`LinuxTimezone@1`](docs/tasks/LinuxTimezone.md) | linux-x64 | Set the time zone of the agent's machine, and whether the hardware clock keeps UTC or local time, changing only what differs. |
| [`LinuxUnarchive@1`](docs/tasks/LinuxUnarchive.md) | linux-x64 | Extract a zip, tar, .tar.gz, .tar.bz2, .tar.xz or .tar.zst archive into a folder on the agent's machine, writing only the entries that differ and never outside that folder. |
| [`LinuxUri@1`](docs/tasks/LinuxUri.md) | linux-x64 | Send an HTTP or HTTPS request from the agent's machine, check its status, and give the response to later steps or save it in a file. |
| [`LinuxUser@1`](docs/tasks/LinuxUser.md) | linux-x64 | Create, change or remove a local user account on the agent's machine, changing only what differs. |
| [`LinuxWaitFor@1`](docs/tasks/LinuxWaitFor.md) | linux-x64 | Wait until a TCP port opens, closes or has no active connections left, or a file appears, disappears or holds a pattern, and fail when the timeout passes. |
| [`LinuxYumRepository@1`](docs/tasks/LinuxYumRepository.md) | linux-x64 | Keep one repository section in a dnf or yum .repo file with the given settings, or remove it, leaving the rest of the file as it is. |

## Windows

| Task | Runs on | What it does |
|---|---|---|
| [`WinAcl@1`](docs/tasks/WinAcl.md) | windows-x64 | Give or remove one account's access to a file or folder, and set its owner and inheritance, changing only what differs. |
| [`WinAclInheritance@1`](docs/tasks/WinAclInheritance.md) | windows-x64 | Turn on or off whether a file or folder takes its access entries from its parent folder, changing only what differs. |
| [`WinAuditPolicySystem@1`](docs/tasks/WinAuditPolicySystem.md) | windows-x64 | Set which events of an audit category or subcategory the machine writes to the Security log, success, failure or none, changing only what differs. |
| [`WinAuditRule@1`](docs/tasks/WinAuditRule.md) | windows-x64 | Add, change or remove one account's audit entry on a file, folder or registry key, so Windows logs that account's access to it. |
| [`WinAutoLogon@1`](docs/tasks/WinAutoLogon.md) | windows-x64 | Turn on automatic logon of one account at start-up, with its password kept as an LSA secret, or turn it off. |
| [`WinCapability@1`](docs/tasks/WinCapability.md) | windows-x64 | Add or remove Windows capabilities (features on demand), such as OpenSSH.Server, on the agent's machine, changing only what differs. |
| [`WinCapabilityInfo@1`](docs/tasks/WinCapabilityInfo.md) | windows-x64 | List the Windows capabilities (features on demand), such as OpenSSH.Server, of the agent's machine with their state and sizes, changing nothing; DISM needs an agent running as administrator, also to read. |
| [`WinCertificate@1`](docs/tasks/WinCertificate.md) | windows-x64 | Import a certificate into a Windows certificate store, or remove one, changing nothing when it is already as wanted. |
| [`WinCertificateInfo@1`](docs/tasks/WinCertificateInfo.md) | windows-x64 | List the certificates of a certificate store on the agent's machine, with their names, dates, key usages and whether a private key is linked, changing nothing. |
| [`WinChocolatey@1`](docs/tasks/WinChocolatey.md) | windows-x64 | Install, upgrade or remove Chocolatey packages on the agent's machine, only when they are not already in the wanted state. |
| [`WinCommand@1`](docs/tasks/WinCommand.md) | windows-x64 | Run one program on the agent's Windows machine without a shell, unless a creates or removes path says it already ran. |
| [`WinComputerDescription@1`](docs/tasks/WinComputerDescription.md) | windows-x64 | Set the agent machine's description and its registered owner and organization. |
| [`WinCopy@1`](docs/tasks/WinCopy.md) | windows-x64 | Copy a file, a folder or given text to a path on a Windows machine, writing only the files whose content differs. |
| [`WinCredential@1`](docs/tasks/WinCredential.md) | windows-x64 | Create, change or remove one Credential Manager entry of the account the agent runs as. |
| [`WinDhcpLease@1`](docs/tasks/WinDhcpLease.md) | windows-x64 | Turn an IPv4 lease of the DHCP Server on the agent's machine into a reservation, or create, change, release or remove a lease or reservation. |
| [`WinDiskInfo@1`](docs/tasks/WinDiskInfo.md) | windows-x64 | List the disks of a Windows machine, or the one picked by number, unique id or path, with their partitions, volumes and backing devices, changing nothing. |
| [`WinDnsClient@1`](docs/tasks/WinDnsClient.md) | windows-x64 | Set the DNS servers of a network adapter on the agent's machine, or give them back to DHCP, changing only the adapters whose list differs. |
| [`WinDnsRecord@1`](docs/tasks/WinDnsRecord.md) | windows-x64 | Keep the records of one name and type in a zone of the DNS Server on the agent's machine, adding and removing only the values that differ. |
| [`WinDnsRecordInfo@1`](docs/tasks/WinDnsRecordInfo.md) | windows-x64 | List the records of a zone on the DNS server running on this Windows machine, all of them or those of one name or type, changing nothing. |
| [`WinDnsZone@1`](docs/tasks/WinDnsZone.md) | windows-x64 | Create, change or remove a zone on the DNS Server of the agent's machine, changing only the settings that differ. |
| [`WinDsc3@1`](docs/tasks/WinDsc3.md) | windows-x64 | Test a DSC version 3 configuration document with the dsc command on the agent's machine, and set it only when a resource is not in its desired state. |
| [`WinEnvironment@1`](docs/tasks/WinEnvironment.md) | windows-x64 | Set, extend or remove a lasting environment variable on the agent's machine, changing only what differs. |
| [`WinEventlog@1`](docs/tasks/WinEventlog.md) | windows-x64 | Create, change, clear or remove a classic event log and its sources on the agent's machine, changing only what differs. |
| [`WinFacts@1`](docs/tasks/WinFacts.md) | windows-x64 | Gather facts about the agent's Windows machine (version, names, domain, memory, processors, network, BIOS, virtualization, environment, uptime, PowerShell version and local fact files) into a JSON result and output variables, changing nothing. |
| [`WinFeature@1`](docs/tasks/WinFeature.md) | windows-x64 | Install or remove Windows Server roles and features, or Windows optional features on a client, on the agent's machine, changing only what differs. |
| [`WinFeatureInfo@1`](docs/tasks/WinFeatureInfo.md) | windows-x64 | List the Windows features of the agent's machine (Server roles and features, or a client's optional features) and whether each is installed, changing nothing. |
| [`WinFile@1`](docs/tasks/WinFile.md) | windows-x64 | Make sure a path on a Windows machine is a file or a folder, or is gone, with the wanted read-only and hidden attributes. |
| [`WinFileCompression@1`](docs/tasks/WinFileCompression.md) | windows-x64 | Turn NTFS compression on or off for a file or folder, and optionally for everything in the folder, changing only what differs. |
| [`WinFind@1`](docs/tasks/WinFind.md) | windows-x64 | List the files, folders or links under folders on a Windows machine that match name, age and size rules, with their attributes, changing nothing. |
| [`WinFirewall@1`](docs/tasks/WinFirewall.md) | windows-x64 | Turn the Windows firewall on or off for the Domain, Private and Public profiles and set their default inbound and outbound actions, changing only what differs. |
| [`WinFirewallRule@1`](docs/tasks/WinFirewallRule.md) | windows-x64 | Create, update or remove a Windows Defender Firewall rule on the agent's machine, changing only the settings that differ. |
| [`WinFirewallRuleInfo@1`](docs/tasks/WinFirewallRuleInfo.md) | windows-x64 | List the rules of the agent's Windows firewall with their direction, action, ports, addresses, program and profiles, changing nothing. |
| [`WinFormat@1`](docs/tasks/WinFormat.md) | windows-x64 | Format a volume of the agent's machine with a file system and label, only when it does not have that file system yet; never the Windows volume or the one holding the agent. |
| [`WinFormatInfo@1`](docs/tasks/WinFormatInfo.md) | windows-x64 | List the volumes of a Windows machine with their file system, label, allocation unit size and free space, or the one picked by drive letter, path or label, changing nothing. |
| [`WinGetUrl@1`](docs/tasks/WinGetUrl.md) | windows-x64 | Download a file over HTTP or HTTPS to the Windows agent's machine, replacing it only when its content differs and keeping its permissions. |
| [`WinGroup@1`](docs/tasks/WinGroup.md) | windows-x64 | Create, change or remove a local group on the agent's machine and its members, changing only what differs. |
| [`WinGroupMembership@1`](docs/tasks/WinGroupMembership.md) | windows-x64 | Add or remove members of an existing local group on the agent's machine, or make the listed members the only ones, changing only what differs. |
| [`WinHostname@1`](docs/tasks/WinHostname.md) | windows-x64 | Rename the agent's machine, to take effect at the next restart, which this task never starts. |
| [`WinHosts@1`](docs/tasks/WinHosts.md) | windows-x64 | Make sure a host name maps to an IP address in the Windows hosts file, or is gone from it, keeping comments and other lines. |
| [`WinHotfix@1`](docs/tasks/WinHotfix.md) | windows-x64 | Install or remove a Windows update from an .msu or .cab file on the agent's machine; it never restarts the machine and sets rebootRequired instead. |
| [`WinHttpProxy@1`](docs/tasks/WinHttpProxy.md) | windows-x64 | Sets the machine-wide WinHTTP proxy that netsh winhttp shows, or turns it off for direct access. |
| [`WinInetProxy@1`](docs/tasks/WinInetProxy.md) | windows-x64 | Sets the Internet Options proxy of the account the agent runs as, for the LAN or one dial-up or VPN connection. |
| [`WinInitializeDisk@1`](docs/tasks/WinInitializeDisk.md) | windows-x64 | Initialize a new, empty disk of the agent's machine with a GPT or MBR partition style, and bring it online or take it offline; never the system or boot disk. |
| [`WinInitializeDiskInfo@1`](docs/tasks/WinInitializeDiskInfo.md) | windows-x64 | List the disks of a Windows machine with their partition style and whether they are initialized, online and writable, or the one picked by number, unique id or path, changing nothing. |
| [`WinLineInFile@1`](docs/tasks/WinLineInFile.md) | windows-x64 | Make sure one line is in a text file on a Windows machine, or is not, keeping the file's encoding and line endings. |
| [`WinListenPortsFacts@1`](docs/tasks/WinListenPortsFacts.md) | windows-x64 | List the TCP and UDP ports open on the agent's Windows machine, with the process, account and start time that own each, into a JSON result and output variables, changing nothing. |
| [`WinMappedDrive@1`](docs/tasks/WinMappedDrive.md) | windows-x64 | Map a drive letter to a network share for the account the agent runs as, or remove the mapping, changing only what differs. |
| [`WinOptionalFeature@1`](docs/tasks/WinOptionalFeature.md) | windows-x64 | Enable or disable Windows optional features by their DISM names on the agent's machine, changing only what differs. |
| [`WinOwner@1`](docs/tasks/WinOwner.md) | windows-x64 | Make one account the owner of a file or folder, and optionally of everything in the folder, changing only what differs. |
| [`WinPackage@1`](docs/tasks/WinPackage.md) | windows-x64 | Install or remove an MSI, MSP, EXE or MSIX package on the agent's machine, only when it is not already in the wanted state. |
| [`WinPageFile@1`](docs/tasks/WinPageFile.md) | windows-x64 | Set the page file of the agent's machine to system-managed sizes for all drives, or set or remove the page file of one drive, changing only what differs. |
| [`WinPartition@1`](docs/tasks/WinPartition.md) | windows-x64 | Create, resize, change or remove a partition of a disk of the agent's machine, changing only what differs; never removes or shrinks the Windows partition or the one holding the agent. |
| [`WinPartitionInfo@1`](docs/tasks/WinPartitionInfo.md) | windows-x64 | List the partitions of the disks on a Windows machine, or the ones picked by disk, number or drive letter, changing nothing. |
| [`WinPath@1`](docs/tasks/WinPath.md) | windows-x64 | Add folders to, or remove them from, a lasting path-like environment variable such as PATH, keeping its other entries. |
| [`WinPowershell@1`](docs/tasks/WinPowershell.md) | windows-x64 | Run a PowerShell script on the agent's machine that reports through an $mz object whether it changed anything, whether it failed, and a result for later steps. |
| [`WinProductFacts@1`](docs/tasks/WinProductFacts.md) | windows-x64 | Read the Windows product id, edition, license channel and activation state, whether the firmware holds a product key, and the BIOS facts of the agent's machine into a JSON result and output variables, changing nothing. |
| [`WinReboot@1`](docs/tasks/WinReboot.md) | windows-x64 | Ask the agent to restart its Windows machine after the job ends and its result is sent; put the checks that need the restarted machine in a later job on the same agent. |
| [`WinRebootInfo@1`](docs/tasks/WinRebootInfo.md) | windows-x64 | Read whether the agent's Windows machine waits for a restart, and why, from the registry markers that servicing, Windows Update, file renames, a computer rename and a domain join leave, changing nothing and never restarting. |
| [`WinRegStat@1`](docs/tasks/WinRegStat.md) | windows-x64 | Read whether a registry key or value exists, with its type and data, the key's subkeys and its values, into a JSON result and output variables, changing nothing. |
| [`WinRegion@1`](docs/tasks/WinRegion.md) | windows-x64 | Set the home location, regional format and system locale, and copy them to the welcome screen and new user profiles. |
| [`WinRegistry@1`](docs/tasks/WinRegistry.md) | windows-x64 | Create, set or delete a registry key or value on the agent's machine, changing only what differs. |
| [`WinRobocopy@1`](docs/tasks/WinRobocopy.md) | windows-x64 | Copy or mirror a folder on the agent's machine with robocopy.exe, copying only the files that differ. |
| [`WinRoute@1`](docs/tasks/WinRoute.md) | windows-x64 | Adds a static IPv4 route that is kept across restarts, or removes it. |
| [`WinScheduledTask@1`](docs/tasks/WinScheduledTask.md) | windows-x64 | Create, change or remove a Task Scheduler task on the agent's machine, changing only the parts that differ. |
| [`WinScheduledTaskInfo@1`](docs/tasks/WinScheduledTaskInfo.md) | windows-x64 | List the tasks of a Task Scheduler folder on the agent's machine, and read one task's actions, triggers, account, settings and last and next run, changing nothing. |
| [`WinService@1`](docs/tasks/WinService.md) | windows-x64 | Create, configure, start, stop, pause or delete a Windows service on the agent's machine, changing only what differs. |
| [`WinServiceInfo@1`](docs/tasks/WinServiceInfo.md) | windows-x64 | List the Windows services and drivers of the agent's machine with their state, start mode, account, failure actions and triggers, changing nothing. |
| [`WinShare@1`](docs/tasks/WinShare.md) | windows-x64 | Create, change or remove an SMB file share on the agent's machine, changing only the settings and access entries that differ. |
| [`WinShell@1`](docs/tasks/WinShell.md) | windows-x64 | Run a script on the agent's Windows machine with PowerShell, cmd or another shell, unless a creates or removes path says it already ran. |
| [`WinSlurp@1`](docs/tasks/WinSlurp.md) | windows-x64 | Read a small file on a Windows machine and set its bytes, base64 encoded, as an output variable, changing nothing. |
| [`WinStat@1`](docs/tasks/WinStat.md) | windows-x64 | Read facts about a file, folder or link on a Windows machine, such as its size, times, owner and version, and set them as output variables, changing nothing. |
| [`WinTempfile@1`](docs/tasks/WinTempfile.md) | windows-x64 | Create a new, empty file or folder with a unique name on a Windows machine and set its path as an output variable. |
| [`WinTemplate@1`](docs/tasks/WinTemplate.md) | windows-x64 | Render a Jinja2-style template file with the job's variables and write the result to a file on a Windows machine, only when its content differs. |
| [`WinTimezone@1`](docs/tasks/WinTimezone.md) | windows-x64 | Set the time zone of the agent's Windows machine, changing it only when it differs. |
| [`WinUpdates@1`](docs/tasks/WinUpdates.md) | windows-x64 | Search for, download or install Windows updates on the agent's machine through the Windows Update Agent; sets rebootRequired when a restart is due, and can have the agent restart the machine after the job. |
| [`WinUri@1`](docs/tasks/WinUri.md) | windows-x64 | Send an HTTP or HTTPS request from the Windows agent's machine, check its status, and set the answer as outputs or save it to a file. |
| [`WinUser@1`](docs/tasks/WinUser.md) | windows-x64 | Create, change or remove a local user account on the agent's machine and its local groups, changing only what differs. |
| [`WinUserProfile@1`](docs/tasks/WinUserProfile.md) | windows-x64 | Create the profile folder of a local or domain user on the agent's machine, or remove one, changing only what differs. |
| [`WinUserRight@1`](docs/tasks/WinUserRight.md) | windows-x64 | Grant or revoke a user right or privilege, such as Log on as a service, for users and groups in the agent machine's local security policy, changing only what differs. |
| [`WinWaitFor@1`](docs/tasks/WinWaitFor.md) | windows-x64 | Wait until a TCP port opens or closes, or a file appears, disappears or holds a pattern, and fail when the timeout passes. |
| [`WinWhoami@1`](docs/tasks/WinWhoami.md) | windows-x64 | Read the account the agent runs as, with its SID, groups, privileges, account rights, logon session and integrity level, into a JSON result and output variables, changing nothing. |

## IIS

These need a Windows Server agent with the Web Server (IIS) role and its IIS Management Scripts and Tools. They read and write IIS's own configuration, so even `checkOnly` and the info tasks need an agent running as administrator.

| Task | Runs on | What it does |
|---|---|---|
| [`WinIisAuthentication@1`](docs/tasks/WinIisAuthentication.md) | windows-x64 | Turns one IIS authentication method on or off for a website or application, and sets the Windows authentication providers and options. |
| [`WinIisPageOrder@1`](docs/tasks/WinIisPageOrder.md) | windows-x64 | Sets the ordered list of default documents IIS tries for a website or application. |
| [`WinIisVirtualDirectory@1`](docs/tasks/WinIisVirtualDirectory.md) | windows-x64 | Create, change or remove a virtual directory in an IIS site or web application of the agent's machine, changing only the settings that differ. |
| [`WinIisVirtualDirectoryInfo@1`](docs/tasks/WinIisVirtualDirectoryInfo.md) | windows-x64 | List the virtual directories of the IIS sites on the agent's machine with their folder and account, changing nothing. |
| [`WinIisWebAppPool@1`](docs/tasks/WinIisWebAppPool.md) | windows-x64 | Create, change, start, stop, recycle or remove an IIS application pool on the agent's machine, changing only the settings that differ. |
| [`WinIisWebAppPoolInfo@1`](docs/tasks/WinIisWebAppPoolInfo.md) | windows-x64 | List the IIS application pools of the agent's machine with their state and every setting, changing nothing. |
| [`WinIisWebApplication@1`](docs/tasks/WinIisWebApplication.md) | windows-x64 | Create, change or remove a web application in an IIS site of the agent's machine, changing only the settings that differ. |
| [`WinIisWebApplicationInfo@1`](docs/tasks/WinIisWebApplicationInfo.md) | windows-x64 | List the web applications of the IIS sites on the agent's machine with their folder, application pool and account, changing nothing. |
| [`WinIisWebsite@1`](docs/tasks/WinIisWebsite.md) | windows-x64 | Create, change, start, stop, restart or remove an IIS website and its bindings on the agent's machine, changing only what differs. |
| [`WinIisWebsiteInfo@1`](docs/tasks/WinIisWebsiteInfo.md) | windows-x64 | List the IIS websites of the agent's machine with their id, state, path, app pool and bindings, changing nothing. |

## Containers and clusters

These drive the `docker`, `kubectl` and `helm` CLIs, which must be on the agent's `PATH`, and run on Linux and Windows agents. They talk to the agent's Docker daemon (or the one `dockerHost` names) and to the cluster that a `kubernetes` connection, a kubeconfig file or the CLI's own default points to.

| Task | Runs on | What it does |
|---|---|---|
| [`DockerCompose@1`](docs/tasks/DockerCompose.md) | linux-x64, windows-x64 | Bring a Docker Compose project up, stop it, restart it or take it down on the agent's Docker daemon, reporting a change only when its containers, networks or volumes change. |
| [`DockerConfig@1`](docs/tasks/DockerConfig.md) | linux-x64, windows-x64 | Create, replace or remove a Docker swarm config on the agent's swarm manager, with its labels, template driver and optional rolling versions. |
| [`DockerContainer@1`](docs/tasks/DockerContainer.md) | linux-x64, windows-x64 | Create, update, recreate, start, stop or remove a Docker container on the agent's Docker daemon, comparing every option given with the container that exists. |
| [`DockerContainerCopyInto@1`](docs/tasks/DockerContainerCopyInto.md) | linux-x64, windows-x64 | Copy a file or a text into a Docker container, running or stopped, with its mode and owner, only when the file there differs. |
| [`DockerContainerExec@1`](docs/tasks/DockerContainerExec.md) | linux-x64, windows-x64 | Run one command inside a running Docker container with docker exec, with no shell, and keep its exit code and output. |
| [`DockerContainerFacts@1`](docs/tasks/DockerContainerFacts.md) | linux-x64, windows-x64 | Tell whether the agent runs inside a container, with the container's ID and engine, from the signs the engine leaves on the machine, changing nothing. |
| [`DockerContainerInfo@1`](docs/tasks/DockerContainerInfo.md) | linux-x64, windows-x64 | Read whether a Docker container exists on the agent's Docker daemon and what docker container inspect says about it, changing nothing. Env values, log, storage, volume and network driver options, the command's arguments (all but the program), the health-check test (all but its first word) and output, and labels that look like a credential are shown as (hidden), as they can hold secrets. |
| [`DockerContextInfo@1`](docs/tasks/DockerContextInfo.md) | linux-x64, windows-x64 | List the docker CLI contexts of the agent's user, with each one's daemon address (without its user part or query) and TLS settings, changing nothing. |
| [`DockerHostInfo@1`](docs/tasks/DockerHostInfo.md) | linux-x64, windows-x64 | Read the agent's Docker daemon, with its version and settings and, when asked, its containers, images, networks, volumes and disk use, changing nothing. |
| [`DockerImageExport@1`](docs/tasks/DockerImageExport.md) | linux-x64, windows-x64 | Save one or more images of the agent's Docker daemon to a tar archive on the agent, unless the archive already holds the same images. |
| [`DockerImageInfo@1`](docs/tasks/DockerImageInfo.md) | linux-x64, windows-x64 | Read the details of images on the agent's Docker daemon, by name or all of them, changing nothing. |
| [`DockerImageLoad@1`](docs/tasks/DockerImageLoad.md) | linux-x64, windows-x64 | Load the images of a tar archive on the agent into the agent's Docker daemon, unless the daemon already has them under the same names. |
| [`DockerImagePull@1`](docs/tasks/DockerImagePull.md) | linux-x64, windows-x64 | Pull a container image from a registry onto the agent's Docker daemon, always or only when it is missing, signing in through a registry connection when one is given. |
| [`DockerImageRemove@1`](docs/tasks/DockerImageRemove.md) | linux-x64, windows-x64 | Remove an image name, or an image, from the agent's Docker daemon when it is there. |
| [`DockerImageTag@1`](docs/tasks/DockerImageTag.md) | linux-x64, windows-x64 | Give an image on the agent's Docker daemon one or more new names, keeping or moving names that another image already has. |
| [`DockerNetwork@1`](docs/tasks/DockerNetwork.md) | linux-x64, windows-x64 | Create, recreate or remove a Docker network on the agent's Docker daemon, with its driver, address ranges, options and labels, and connect containers to it. |
| [`DockerNetworkInfo@1`](docs/tasks/DockerNetworkInfo.md) | linux-x64, windows-x64 | Read one Docker network of the agent's Docker daemon, with its driver, address ranges, options and connected containers, changing nothing. Every driver and IPAM option value, and each label that looks like a credential, is shown as (hidden), as they can hold secrets. |
| [`DockerNode@1`](docs/tasks/DockerNode.md) | linux-x64, windows-x64 | Set the labels, availability and role of a node of the Docker swarm the agent's Docker daemon manages. |
| [`DockerNodeInfo@1`](docs/tasks/DockerNodeInfo.md) | linux-x64, windows-x64 | Read the nodes of the Docker swarm the agent's Docker daemon manages, as JSON, and change nothing. |
| [`DockerPlugin@1`](docs/tasks/DockerPlugin.md) | linux-x64, windows-x64 | Install, configure, enable, disable or remove a Docker managed plugin on the agent's Docker daemon. |
| [`DockerPrune@1`](docs/tasks/DockerPrune.md) | linux-x64, windows-x64 | Remove unused Docker containers, images, networks, volumes or build cache on the agent's Docker daemon, each only when selected, with filters. |
| [`DockerSecret@1`](docs/tasks/DockerSecret.md) | linux-x64, windows-x64 | Create, replace or remove a Docker swarm secret on the agent's swarm manager, with its labels and optional rolling versions. |
| [`DockerStack@1`](docs/tasks/DockerStack.md) | linux-x64, windows-x64 | Deploy a Docker swarm stack from compose files, or remove it, on the agent's swarm manager. |
| [`DockerStackInfo@1`](docs/tasks/DockerStackInfo.md) | linux-x64, windows-x64 | List the Docker swarm stacks of the agent's swarm manager, with each stack's service count, changing nothing. |
| [`DockerStackTaskInfo@1`](docs/tasks/DockerStackTaskInfo.md) | linux-x64, windows-x64 | List the tasks (containers) of one Docker swarm stack, with their node, image and state, changing nothing. |
| [`DockerSwarm@1`](docs/tasks/DockerSwarm.md) | linux-x64, windows-x64 | Create, join, update or leave a Docker swarm on the agent's Docker daemon, or remove a stopped node from it. |
| [`DockerSwarmInfo@1`](docs/tasks/DockerSwarmInfo.md) | linux-x64, windows-x64 | Read whether the agent's Docker daemon is in a swarm and a manager, and optionally the swarm's nodes, services and tasks, and change nothing. |
| [`DockerSwarmService@1`](docs/tasks/DockerSwarmService.md) | linux-x64, windows-x64 | Create, update or remove a Docker swarm service on the swarm manager the agent's Docker daemon is, with its image, command, environment, mounts, networks, ports, replicas, placement, resources, policies and health check. |
| [`DockerSwarmServiceInfo@1`](docs/tasks/DockerSwarmServiceInfo.md) | linux-x64, windows-x64 | Read one Docker swarm service from the swarm manager the agent's Docker daemon is, as JSON with its environment values, driver options, command words after the program and credential-like labels hidden, changing nothing. |
| [`DockerVolume@1`](docs/tasks/DockerVolume.md) | linux-x64, windows-x64 | Create, recreate or remove a Docker volume on the agent's Docker daemon, with its driver, driver options and labels. |
| [`DockerVolumeInfo@1`](docs/tasks/DockerVolumeInfo.md) | linux-x64, windows-x64 | Read one Docker volume of the agent's Docker daemon, with its driver, options, labels and mount point, changing nothing. Every option value, and each label that looks like a credential, is shown as (hidden), as they can hold secrets. |
| [`KubeClusterInfo@1`](docs/tasks/KubeClusterInfo.md) | linux-x64, windows-x64 | Read a Kubernetes cluster's version and the API groups and resources it serves, changing nothing. |
| [`KubeConfig@1`](docs/tasks/KubeConfig.md) | linux-x64, windows-x64 | Build or update a kubeconfig file from given clusters, users and contexts, writing it only when its content changes; on Linux it is made readable by its owner only, on Windows an existing file keeps its permissions and a new one gets its folder's. |
| [`KubeCp@1`](docs/tasks/KubeCp.md) | linux-x64, windows-x64 | Copy a file or folder from the agent into a container of a Kubernetes pod, or out of it, with kubectl cp; every copy reports changed, as the two sides are not compared. |
| [`KubeDrain@1`](docs/tasks/KubeDrain.md) | linux-x64, windows-x64 | Drain, cordon or uncordon a Kubernetes node with kubectl, changing nothing when the node is that way already. |
| [`KubeInfo@1`](docs/tasks/KubeInfo.md) | linux-x64, windows-x64 | Read Kubernetes objects of one kind with kubectl, by name or selectors, optionally waiting until they are ready, changing nothing. What can be a credential becomes (hidden), its key names kept - every value of a Secret's data, stringData and annotations, and of a StorageClass's parameters; in any object kubectl's last-applied annotation, every env value, every args item, every command item after the program, csi volumeAttributes and flexVolume options values, and the value after = of each mountOptions item. |
| [`KubeTaint@1`](docs/tasks/KubeTaint.md) | linux-x64, windows-x64 | Add or remove taints on a Kubernetes node with kubectl, changing only the taints that differ. |
| [`HelmInfo@1`](docs/tasks/HelmInfo.md) | linux-x64, windows-x64 | Read one helm release of a Kubernetes cluster, with its state, chart, values, notes, manifest and hooks; changes nothing. The json output holds the release's name, namespace, revision, updated, status, chart and app_version only; values, notes, manifest and hooks can hold passwords and Secrets, so they are only in the file resultFile in the job's temp folder (mode 0600 on Linux). |
| [`HelmPlugin@1`](docs/tasks/HelmPlugin.md) | linux-x64, windows-x64 | Install, update or remove a helm plugin of the agent's user, changing only what differs. |
| [`HelmPluginInfo@1`](docs/tasks/HelmPluginInfo.md) | linux-x64, windows-x64 | List the helm plugins installed for the agent's user, or one of them, with their versions; changes nothing. |
| [`HelmPull@1`](docs/tasks/HelmPull.md) | linux-x64, windows-x64 | Download a helm chart into a folder on the agent, as a .tgz or unpacked, unless that version is already there. |
| [`HelmRepository@1`](docs/tasks/HelmRepository.md) | linux-x64, windows-x64 | Add or remove a chart repository in the helm configuration of the agent's user, changing it only when it differs. |

## Which one to use

- **LinuxPackage or LinuxApt / LinuxDnf / LinuxDnf5:** LinuxPackage picks the package manager itself and covers install, remove and upgrade. Use a manager's own task for what only it has, such as apt's cache and dpkg options or dnf's repository, security and bugfix filters.
- **LinuxService or LinuxSystemd / LinuxSysvinit:** LinuxService covers the usual start, stop and enable. LinuxSystemd adds masking, user scopes, re-exec, and the unit's state as outputs; LinuxSysvinit is for hosts without systemd.
- **LinuxPackageRepo or LinuxAptRepository / LinuxDeb822Repository / LinuxYumRepository:** LinuxPackageRepo is the short form for one repository and its key. The others take every option of their file format.
- **LinuxCommand, LinuxShell, LinuxScript or the built-in BashScript:** the built-in task runs a script as a pipeline step. The Linux* tasks add `creates`/`removes` gates and the `changed` and `rc` outputs; LinuxCommand runs a program with no shell at all.
- **LinuxGit or the built-in `checkout`:** `checkout` fetches the pipeline's own repository into the working folder. LinuxGit keeps another repository at a path on the machine, at a branch, tag or commit.
- **LinuxCopy / WinCopy or the built-in FileCopy:** the Linux and Win tasks set the owner, mode or ACL, write only files that differ and set `changed`; FileCopy copies build output between folders.
- **WinFeature or WinOptionalFeature:** WinFeature is for Windows Server roles by their Server Manager names (Web-Server). WinOptionalFeature is for feature names on any edition (TelnetClient, Microsoft-Windows-Subsystem-Linux).
- **WinDsc3:** runs a configuration document with the `dsc` command of DSC 3. There is no task for PowerShell DSC 1.1 or 2: its Invoke-DscResource needs the WinRM service, and the tasks need no WinRM.
- **WinIis\* or the built-in IISSiteManage / IISSiteDeploy:** the built-in tasks install IIS, run appcmd and deploy or restore a site's files. The WinIis* tasks keep one site, pool, application or setting as given, with `changed` and `checkOnly`.
- **The built-in Docker task or DockerContainer / DockerImage\*:** the built-in task builds and pushes images, signs in to a registry through a connection, and starts or stops a container by name. DockerContainer keeps one container as given, comparing its options and recreating it only when they differ; DockerImagePull, DockerImageTag, DockerImageRemove, DockerImageExport and DockerImageLoad manage the images already on the daemon. Each sets `changed` and takes `checkOnly`. For compose files, the built-in ComposeServices runs any compose command; DockerCompose keeps a project up, stopped or down and reports a change only when it made one.
- **The built-in K8sManifest / KubectlRun or Kube\*:** K8sManifest deploys manifests and waits for the rollout, swapping image tags and adding pull secrets, and patches, scales and deletes objects; KubectlRun runs one kubectl command. The Kube* tasks read the cluster (KubeInfo, KubeClusterInfo), build a kubeconfig (KubeConfig), copy files with a pod (KubeCp) and manage nodes (KubeDrain, KubeTaint), each with `changed` and `checkOnly` where it can change something.
- **The built-in HelmRun or Helm\*:** HelmRun installs, upgrades, rolls back and removes releases and packages charts. The Helm* tasks set up the agent's helm itself: chart repositories (HelmRepository), plugins (HelmPlugin), a chart download (HelmPull), and read a release (HelmInfo) or the plugins (HelmPluginInfo).

## Steps that need no task

Some steps of a configuration script are part of the pipeline itself:

| The step | In a pipeline |
|---|---|
| Include or import other steps, a role or a whole script | Templates with parameters ([docs/templates.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/templates.md)) |
| Check the arguments a set of steps takes | Typed template parameters |
| Add a host, or group hosts | Environment resources and their tags ([docs/environments-and-approvals.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/environments-and-approvals.md)) |
| Stop early, skip, or run only after other steps | `condition:`, `dependsOn` and stage settings ([docs/expressions.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/expressions.md)) |
| Record numbers or a summary for the run | The `task.uploadsummary` logging command ([docs/logging-commands.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/logging-commands.md)) |
| Run a step in the background and check on it later | Steps run one after another; set `timeoutInMinutes` on a long one |
| Wait for a machine to come back | The agent's own heartbeat, and `offlineTargets` for a deployment ([docs/deployment-strategies.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/deployment-strategies.md)) |
| Run a raw command without the usual tools | LinuxShell: the agent needs no interpreter on the machine |
| Ask a person to confirm | A ManualApproval or ManualPause step in a server job, or an approval on the environment |
| Restart the machine | `LinuxReboot` or `WinReboot` (or `WinUpdates` with `reboot: true`): the agent restarts the machine after the job ends, so put the checks that need the restarted machine in a later job on the same agent ([docs/agents.md](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/agents.md#restarting-the-machine)). Other tasks that need a restart set the `rebootRequired` (or `restartNeeded`) output and never restart. |

## Layout

```
Minzo-Dev-tasks/
  internal/task/        inputs, logging commands, the changed/checkOnly rule
  internal/textfile/    read and write a file keeping its line endings, owner, mode and ACL
  internal/...          other shared code: cmdrun, docker, kube, httpget, checksum, jinja, yamlite, winps, infoout, textdiff and others
  common/<Name>/        a Play*, Docker*, Kube* or Helm* task, built for Linux and Windows
  linux/<Name>/         a Linux task: task.yaml, doc.yml, main.go, its logic and tests
  linux/internal/       code shared by Linux tasks (fileattrs, urltask, negtest)
  windows/<Name>/       a Windows task: the same, with the Windows calls in *_windows.go
  windows/internal/     code shared by Windows tasks (check, web, dism, cmdline and others)
  docs/                 yaml-reference.md, and tasks/ with one generated page per task
  parity/               the options each task covers, checked by go test ./parity/
  tools/bundle/         writes the zip, as the build image has no zip tool
  tools/docgen/         writes docs/tasks/ from each task.yaml and doc.yml, and checks them
  build.sh              tests, builds and zips every task into dist/
```

## Build and import

```bash
bash build.sh                                   # needs Docker; writes dist/<Name>-<version>.zip
minzo-server task import dist/LinuxService-1.1.0.zip
```

Or upload the zip with **Import task** on **Agents > Tasks**, which needs the `tasks.import` permission. A version is imported once, so raise `version` in `task.yaml` for every change. **Delete** on the same screen removes an imported task and needs the `tasks.delete` permission. A bundle holds only `task.yaml` and the programs; the docs stay in this repository.

## Using a task

```yaml
steps:
  - task: LinuxService@1
    name: web                  # a name is needed to read the changed output
    inputs:
      name: nginx
      state: started
      enabled: true
  - script: echo "changed=$(web.changed)"
```

The [YAML reference](docs/yaml-reference.md) has every step key, input type and output form, and each task's page has its own examples.

## The contract every task keeps

- **Idempotent.** A task reads the current state first and changes only what differs. Running it twice in a row changes nothing the second time, except actions that are changes by nature, such as `restarted`.
- **`changed` output.** Every task sets the output variable `changed` to `true` or `false`, also when it fails after a change.
- **`checkOnly` input.** A boolean, default `false`. When `true` the task logs each change as `Would ...`, makes none, and sets `changed` to what a real run would have changed. LinuxWaitFor and WinWaitFor check once, do not wait, and log whether the condition holds now.
- **Plain log text.** A task's own log lines, and the output of a program it runs, never start with `##`: a file name or program output cannot pass for a logging command.
- **Errors.** A task that cannot do its job writes an error issue, sets the result to Failed and exits 1.
- **Optional inputs mean "leave it".** An optional input left out keeps that part of the machine as it is. A few tasks set one whole setting from all their inputs together, and say so in their help: WinDnsClient, WinHttpProxy and WinInetProxy. There an empty input clears that part.

## Rules for a new task

- **Own code only.** These tasks are written from scratch under Apache-2.0. Never copy code or documentation text from tools under another licence, such as GPL-3.0. Similar input names are fine.
- **Names.** `Linux<Thing>` or `Win<Thing>`; `Play<Thing>` for a helper in `common/` that runs on both systems, and `Docker<Thing>`, `Kube<Thing>` or `Helm<Thing>` for a container or cluster task in `common/`. Never the name of a built-in task (docs/tasks/README.md of the server).
- **Handler.** `process` with `target: bin/task` and `platforms: [linux-x64]`, or `target: bin/task.exe` and `platforms: [windows-x64]`. A `common/` task has `target: bin/task` and `platforms: [linux-x64, windows-x64]`; the agent adds `.exe` on Windows. The import checks that the target is a file of the zip, so a Windows target names the `.exe`.
- **Code.** Standard library first; `golang.org/x/sys` is the only other module. Keep the logic testable with the system calls faked, so `go test ./...` passes on any OS.
- **Docs.** Every task folder has a `doc.yml` (summary, needs, every output, two or three examples, notes). After changing a `task.yaml` or `doc.yml`, run `go run ./tools/docgen` to write `docs/tasks/`; `go test ./tools/docgen` (part of `build.sh`) fails when a `doc.yml` is missing or wrong, or a page is out of date.
- A new `id` (a UUID v4) per task, kept the same across its versions.

Changing the machine needs rights the agent may not have. On Windows the agent must run with administrator rights; a `checkOnly` run usually needs only read rights, but tasks whose state only an administrator can read (DISM features and capabilities, user rights, the audit policy, IIS) need administrator rights for `checkOnly` too, and say so in their help. On Linux the packaged agent runs as the `minzo` user, so `systemctl start`, package installs, user and firewall changes and edits of files under `/etc` fail unless the agent runs as root (or, for services, a polkit rule allows that user to manage the units); reading state and `checkOnly` work either way.
