package securityscan

// scanConfig limits the agent to what the report needs: the operating system, the installed packages
// and the configuration checks. It reads no logs, watches no files and runs nothing for the manager.
// The manager often refuses the first packages of a new agent. By default the agent sends them again after
// five minutes.
const scanConfig = `<ossec_config>
  <agent>
    <manager>
      <endpoint>MANAGER_IP</endpoint>
    </manager>
    <enrollment>
      <agent_name>{{server_name}}</agent_name>
      <groups>{{group}}</groups>
    </enrollment>
  </agent>
  <rootcheck><disabled>yes</disabled></rootcheck>
  <syscheck><disabled>yes</disabled></syscheck>
  <active-response><disabled>yes</disabled></active-response>
  <agent-upgrade><enabled>no</enabled></agent-upgrade>
  <wodle name="syscollector">
    <disabled>no</disabled>
    <interval>12h</interval>
    <scan_on_start>yes</scan_on_start>
    <hardware>no</hardware>
    <os>yes</os>
    <network>no</network>
    <packages>yes</packages>
    <ports all="no">no</ports>
    <processes>no</processes>
    <users>no</users>
    <groups>no</groups>
    <services>no</services>
    <browser_extensions>no</browser_extensions>
    <synchronization><interval>30s</interval></synchronization>
  </wodle>
  <sca>
    <enabled>yes</enabled>
    <scan_on_start>yes</scan_on_start>
    <interval>12h</interval>
    <synchronization><interval>30s</interval></synchronization>
  </sca>
  <logging><log_format>plain</log_format></logging>
</ossec_config>
`
