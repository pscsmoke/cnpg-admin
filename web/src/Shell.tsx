import { useEffect, useState, type ReactNode } from 'react'
import {
  ChevronsUpDown,
  Database,
  LayoutGrid,
  LogOut,
  Monitor,
  Moon,
  Plus,
  Search,
  ShieldCheck,
  Boxes,
  Sun,
  type LucideIcon,
} from 'lucide-react'
import { api, signOut, type Fleet as FleetData, type Session } from './api'
import { TABS } from './ClusterPage'
import { href, type Route } from './router'
import { useTheme, type Theme } from './theme'
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from '@/components/ui/breadcrumb'
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandShortcut,
} from '@/components/ui/command'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Separator } from '@/components/ui/separator'
import {
  SIDEBAR_STORAGE_KEY,
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarTrigger,
} from '@/components/ui/sidebar'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { Toaster } from '@/components/toaster'

// Shell is the signed-in frame around every page: the sidebar, a header
// with the breadcrumb, the ⌘K command palette and the theme switch.
export function Shell({ session, route, children }: { session: Session; route: Route; children: ReactNode }) {
  const [open, setOpen] = useState(() => localStorage.getItem(SIDEBAR_STORAGE_KEY) !== 'closed')
  const [palette, setPalette] = useState(false)
  const [theme, setTheme] = useTheme()

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === 'k' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setPalette((p) => !p)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  return (
    <SidebarProvider open={open} onOpenChange={setOpen}>
      <AppSidebar session={session} route={route} />
      <SidebarInset className="min-w-0">
        <header className="bg-background/95 sticky top-0 z-10 flex h-14 shrink-0 items-center gap-2 border-b px-4 backdrop-blur md:rounded-t-xl">
          <SidebarTrigger className="-ml-1" />
          <Separator orientation="vertical" className="mr-2 data-[orientation=vertical]:h-4" />
          <Crumbs route={route} />
          <div className="ml-auto flex items-center gap-2">
            <button
              type="button"
              onClick={() => setPalette(true)}
              className="bg-muted text-muted-foreground hover:text-foreground hidden h-9 w-64 items-center whitespace-nowrap gap-2 rounded-md border px-2.5 text-sm transition-colors md:flex"
            >
              <Search className="size-4" aria-hidden="true" />
              <span className="flex-1 truncate text-left">Search or jump to…</span>
              <kbd className="bg-background rounded border px-1.5 font-mono text-[11px]">⌘K</kbd>
            </button>
            <button
              type="button"
              onClick={() => setPalette(true)}
              aria-label="Search"
              className="hover:bg-accent inline-flex size-9 items-center justify-center rounded-md md:hidden"
            >
              <Search className="size-4" />
            </button>
            <ThemeSwitch theme={theme} onChange={setTheme} />
          </div>
        </header>
        <div className="min-w-0 flex-1">{children}</div>
      </SidebarInset>
      <CommandMenu open={palette} onOpenChange={setPalette} contexts={session.contexts} route={route} setTheme={setTheme} />
      <Toaster />
    </SidebarProvider>
  )
}

function NavItem({ to, icon: Icon, label, active }: { to: string; icon: LucideIcon; label: string; active: boolean }) {
  return (
    <SidebarMenuItem>
      <SidebarMenuButton asChild isActive={active} tooltip={label}>
        <a href={to}>
          <Icon />
          <span>{label}</span>
        </a>
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
}

function AppSidebar({ session, route }: { session: Session; route: Route }) {
  const n = session.contexts.length
  const who = session.mode === 'team' ? session.identity?.name || session.identity?.email || session.identity?.user || 'Signed in' : 'Your kubeconfig user'
  const sub =
    session.mode === 'team'
      ? session.identity?.groups?.length
        ? session.identity.groups.join(', ')
        : 'Team mode'
      : 'Local mode'
  return (
    <Sidebar collapsible="icon" variant="inset">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton size="lg" asChild>
              <a href="#/">
                <span className="bg-sidebar-primary text-sidebar-primary-foreground flex aspect-square size-8 items-center justify-center rounded-lg">
                  <Database className="size-4" />
                </span>
                <span className="grid flex-1 text-left leading-tight">
                  <span className="truncate font-semibold">CNPG Admin</span>
                  <span className="text-sidebar-muted truncate text-xs">
                    {n} context{n === 1 ? '' : 's'} · {session.version}
                  </span>
                </span>
              </a>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupLabel>Fleet</SidebarGroupLabel>
          <SidebarMenu>
            <NavItem to="#/" icon={LayoutGrid} label="Overview" active={route.page === 'fleet' || route.page === 'cluster'} />
            <NavItem to={href({ page: 'create' })} icon={Plus} label="New cluster" active={route.page === 'create'} />
          </SidebarMenu>
        </SidebarGroup>
        <SidebarGroup>
          <SidebarGroupLabel>Operations</SidebarGroupLabel>
          <SidebarMenu>
            <NavItem to={href({ page: 'operator' })} icon={Boxes} label="Operator" active={route.page === 'operator'} />
            <NavItem to={href({ page: 'audit' })} icon={ShieldCheck} label="Audit log" active={route.page === 'audit'} />
          </SidebarMenu>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter>
        <SidebarMenu>
          <SidebarMenuItem>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent">
                  <span className="bg-sidebar-accent flex size-8 shrink-0 items-center justify-center rounded-lg text-sm font-semibold uppercase">
                    {who.slice(0, 1)}
                  </span>
                  <span className="grid flex-1 text-left leading-tight">
                    <span className="truncate text-sm font-medium">{who}</span>
                    <span className="text-sidebar-muted truncate text-xs">{sub}</span>
                  </span>
                  <ChevronsUpDown className="ml-auto size-4" />
                </SidebarMenuButton>
              </DropdownMenuTrigger>
              <DropdownMenuContent side="top" align="start" className="w-64">
                <DropdownMenuLabel className="font-normal">
                  <div className="text-sm font-medium">{who}</div>
                  <div className="text-muted-foreground text-xs">
                    {session.mode === 'team'
                      ? 'Every change runs with your own Kubernetes permissions.'
                      : 'Acting with your kubeconfig credentials.'}
                  </div>
                </DropdownMenuLabel>
                {session.mode === 'team' && (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem onSelect={() => void signOut()}>
                      <LogOut /> Sign out
                    </DropdownMenuItem>
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}

// The cluster page's own tab list, so new tabs show up here too.
const TAB_LABEL: Record<string, string> = Object.fromEntries(TABS)

function Crumbs({ route }: { route: Route }) {
  const items: { label: string; to?: string }[] = [{ label: 'Fleet', to: '#/' }]
  if (route.page === 'fleet') items.push({ label: 'Overview' })
  if (route.page === 'create') items.push({ label: 'New cluster' })
  if (route.page === 'audit') items.splice(0, 1, { label: 'Audit log' })
  if (route.page === 'operator') items.splice(0, 1, { label: 'Operator' })
  if (route.page === 'cluster') {
    items.push({ label: `${route.context} / ${route.namespace}` })
    items.push({ label: route.name, to: href({ ...route, tab: 'overview' }) })
    items.push({ label: TAB_LABEL[route.tab] ?? route.tab })
  }
  return (
    <Breadcrumb className="min-w-0">
      <BreadcrumbList className="flex-nowrap">
        {items.map((it, i) => {
          const last = i === items.length - 1
          return (
            <span key={i} className="contents">
              <BreadcrumbItem className={i > 0 && !last ? 'hidden truncate md:inline-flex' : 'truncate'}>
                {last || !it.to ? <BreadcrumbPage className={last ? '' : 'text-muted-foreground'}>{it.label}</BreadcrumbPage> : <BreadcrumbLink href={it.to}>{it.label}</BreadcrumbLink>}
              </BreadcrumbItem>
              {!last && <BreadcrumbSeparator className={i > 0 ? 'hidden md:block' : ''} />}
            </span>
          )
        })}
      </BreadcrumbList>
    </Breadcrumb>
  )
}

function ThemeSwitch({ theme, onChange }: { theme: Theme; onChange: (t: Theme) => void }) {
  return (
    <ToggleGroup
      type="single"
      value={theme}
      onValueChange={(v) => v && onChange(v as Theme)}
      aria-label="Colour theme"
      className="bg-muted rounded-md p-0.5"
    >
      <ToggleGroupItem value="light" aria-label="Light theme" title="Light" className="data-[state=on]:bg-background h-7 w-8 data-[state=on]:shadow-xs">
        <Sun />
      </ToggleGroupItem>
      <ToggleGroupItem value="dark" aria-label="Dark theme" title="Dark" className="data-[state=on]:bg-background h-7 w-8 data-[state=on]:shadow-xs">
        <Moon />
      </ToggleGroupItem>
      <ToggleGroupItem value="system" aria-label="Follow system theme" title="System" className="data-[state=on]:bg-background h-7 w-8 data-[state=on]:shadow-xs">
        <Monitor />
      </ToggleGroupItem>
    </ToggleGroup>
  )
}

// CommandMenu jumps to any page, any cluster in the fleet, a tab of the
// cluster on screen, or switches the theme. The cluster list loads when the
// palette opens.
function CommandMenu({
  open,
  onOpenChange,
  contexts,
  route,
  setTheme,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  contexts: string[]
  route: Route
  setTheme: (t: Theme) => void
}) {
  const [clusters, setClusters] = useState<{ context: string; namespace: string; name: string; health: string }[]>()
  useEffect(() => {
    if (!open) return
    let live = true
    api<FleetData>('/api/fleet')
      .then((f) => live && setClusters(f.results.flatMap((r) => r.clusters)))
      .catch(() => live && setClusters([]))
    return () => {
      live = false
    }
  }, [open])

  const go = (to: string) => {
    onOpenChange(false)
    window.location.hash = to
  }
  const multi = contexts.length > 1

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="Command palette" description="Jump to a cluster or page, or run a command">
      <CommandInput placeholder="Type a cluster name or a command…" />
      <CommandList>
        <CommandEmpty>{clusters ? 'Nothing matches.' : 'Loading clusters…'}</CommandEmpty>
        {route.page === 'cluster' && (
          <CommandGroup heading={route.name}>
            {Object.entries(TAB_LABEL).map(([tab, label]) => (
              <CommandItem key={tab} value={`${route.name} ${label}`} onSelect={() => go(href({ ...route, tab }))}>
                {label}
              </CommandItem>
            ))}
          </CommandGroup>
        )}
        <CommandGroup heading="Pages">
          <CommandItem onSelect={() => go('#/')}>
            <LayoutGrid /> Fleet overview
          </CommandItem>
          <CommandItem onSelect={() => go(href({ page: 'create' }))}>
            <Plus /> New cluster
          </CommandItem>
          <CommandItem onSelect={() => go(href({ page: 'operator' }))}>
            <Boxes /> Operator
          </CommandItem>
          <CommandItem onSelect={() => go(href({ page: 'audit' }))}>
            <ShieldCheck /> Audit log
          </CommandItem>
        </CommandGroup>
        {clusters && clusters.length > 0 && (
          <CommandGroup heading="Clusters">
            {clusters.map((c) => (
              <CommandItem
                key={`${c.context}/${c.namespace}/${c.name}`}
                value={`${c.name} ${c.namespace} ${c.context}`}
                onSelect={() => go(href({ page: 'cluster', context: c.context, namespace: c.namespace, name: c.name, tab: 'overview' }))}
              >
                <Database />
                <span className="font-medium">{c.name}</span>
                <span className="text-muted-foreground">
                  {multi ? `${c.context} / ` : ''}
                  {c.namespace}
                </span>
                <CommandShortcut>{c.health}</CommandShortcut>
              </CommandItem>
            ))}
          </CommandGroup>
        )}
        <CommandGroup heading="Theme">
          <CommandItem onSelect={() => (setTheme('light'), onOpenChange(false))}>
            <Sun /> Light
          </CommandItem>
          <CommandItem onSelect={() => (setTheme('dark'), onOpenChange(false))}>
            <Moon /> Dark
          </CommandItem>
          <CommandItem onSelect={() => (setTheme('system'), onOpenChange(false))}>
            <Monitor /> Follow system
          </CommandItem>
        </CommandGroup>
      </CommandList>
    </CommandDialog>
  )
}
